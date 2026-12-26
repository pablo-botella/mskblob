// Command mskblob is the CLI for mskblob .blob pack files: read, create, inspect,
// dump and serve them.
//
// A .blob bundles many assets (their bytes plus a self-describing index) into one
// sidecar kept outside the Go binary. This command is the build-time and inspection
// side of the format. See https://pkg.go.dev/github.com/pablo-botella/mskblob for the
// library API used at runtime.
//
// # Usage
//
//	mskblob <command> [flags]
//
// # Commands
//
//   - info                   Print the header (id, entries, dataCRC, size, nocase).
//   - list                   List the header + entries as a markdown table or JSON.
//   - manifest               Scan a directory into a reviewable JSON manifest.
//   - create                 Build a blob from a manifest.
//   - dump                   Round-trip a blob back to files + manifest.json.
//   - serve                  Serve one or more blobs over HTTP from a JSON config:
//     a file, or the one a blob carries inside.
//   - diff                   Write the patch that turns one blob into another.
//   - patch                  Rebuild a blob from an older one plus a patch.
//   - upload                 Store a blob file in an S3-compatible store.
//   - generate-claude-skill  Generate the Claude Code SKILL.md from the ai/ sources.
//   - generate-agent-docs    Generate the agent-agnostic AGENTS.md (Cursor, Aider, etc.).
//
// # Flags
//
// Every option is a named flag, so argument order never matters; a command run with
// no flags prints its own help.
//
//	info      -blob <file|s3://id/key> [-short]
//	list      -blob <file|s3://id/key> [-md | -json] [-o f]
//	manifest  -dir <dir> [-o f] [-base d] [-include g] [-exclude g] [-recurse] [-nocase] [-mime f]
//	create    -manifest <f> -out <blob> [-dir srcdir] [-id guid] [-time t] [-base d] [-nocase] [-strict] [-skip-unchanged] [-credentials f]
//	create    -jobs <file> [-force] [-parallel n] [-credentials f]
//	dump      -blob <file> -baseout <dir> [-manifest f]   (full extraction)
//	dump      -blob <file> -file <key> (-baseout d | -out f | -stdout)   (one entry)
//	serve     -config <file> | -auto <blob>
//	diff      -from <old.blob> -to <new.blob> -out <patch.blob> [-id guid]
//	patch     -from <old.blob> -diff <patch.blob> -out <new.blob>
//	upload    -blob <file> -out <s3://id/key> [-credentials f]
//	generate-claude-skill [-dst f] [-global] [-force]
//	generate-agent-docs   [-dst f] [-force]
//
// info, list, dump and serve also read a blob from an S3-compatible store, named
// s3://id/key, and create and upload write one there. The id is a profile of a JSON
// credentials file (-credentials, or MSKBLOB_CREDENTIALS) that says which store and
// bucket it stands for and where its keys are; never the command line itself.
//
// # Notes
//
// One manifest shape is used throughout (an id plus items). On create the computed
// fields (size, crc32, offset) are ignored and recomputed; a manifest read from a
// blob carries the real values. list prints a markdown document (header section +
// items table) by default, or JSON with -json; output goes to stdout unless -o
// names a file.
//
// A blob is written whole; it is not updatable in place. To change one: dump it,
// edit the files / manifest.json, and create a new blob. The guid is automatic
// unless you pass -id; with a pinned id, create -skip-unchanged makes the build a
// no-op when the output already carries that id.
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/pablo-botella/mskblob"
	"github.com/pablo-botella/mskblob/mskpatch"
)

// started is captured at program start, so create/dump can report the total
// wall-clock: from launch to the moment the file is written and closed.
var started = time.Now()

// buildVersion answers the module version the binary was compiled at — a
// `go install ...@vX.Y.Z` or a tag-stamped build reports that tag and can
// never drift from it. A local `go build` has no tag and says "dev".
func buildVersion() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok || bi.Main.Version == "" || bi.Main.Version == "(devel)" {
		return "dev"
	}
	return bi.Main.Version
}

func main() {
	// mkskill owns the generate commands: CheckParams runs one if mskblob was
	// invoked as such, else falls through to mskblob's own commands. The spec
	// comes composed in the generated embed — no mkskill import needed here.
	if err, done := MkskillSpec.CheckParams(); done {
		return
	} else if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "info":
		err = cmdInfo(os.Args[2:])
	case "list":
		err = cmdListing(os.Args[2:])
	case "manifest":
		err = cmdManifest(os.Args[2:])
	case "create":
		err = cmdCreate(os.Args[2:])
	case "dump":
		err = cmdDump(os.Args[2:])
	case "serve":
		err = cmdServe(os.Args[2:])
	case "diff":
		err = cmdDiff(os.Args[2:])
	case "patch":
		err = cmdPatch(os.Args[2:])
	case "upload":
		err = cmdUpload(os.Args[2:])
	case "version":
		// two truths, both printed when both exist: the embed says which
		// release this claims to be (from the config's version-spec); the
		// build info says what was actually compiled.
		if MkskillSpec.Version != "" {
			fmt.Println("mskblob " + MkskillSpec.Version + " (" + buildVersion() + ")")
		} else {
			fmt.Println("mskblob " + buildVersion())
		}
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %q\nrun `mskblob` with no arguments to see the list of commands.\n", os.Args[1])
		os.Exit(1)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func printJSON(v any) error {
	mj, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(mj))
	return nil
}

func writeJSONFile(path string, v any) error {
	mj, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, append(mj, '\n'), 0o644); err != nil {
		return err
	}
	fmt.Printf("wrote %s\n", path)
	return nil
}

func writeTextFile(path, s string) error {
	if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
		return err
	}
	fmt.Printf("wrote %s\n", path)
	return nil
}

func sortedItems(b *mskblob.Blob) []mskblob.Item {
	items := append([]mskblob.Item(nil), b.Items()...)
	sort.Slice(items, func(i, j int) bool { return items[i].URL < items[j].URL })
	return items
}

// renderTable prints a padded GitHub-style markdown table. right[i] right-aligns
// column i.
func renderTable(headers []string, rows [][]string, right []bool) string {
	w := make([]int, len(headers))
	for i, h := range headers {
		w[i] = len(h)
	}
	for _, r := range rows {
		for i, c := range r {
			if len(c) > w[i] {
				w[i] = len(c)
			}
		}
	}
	pad := func(s string, i int) string {
		gap := strings.Repeat(" ", w[i]-len(s))
		if i < len(right) && right[i] {
			return gap + s
		}
		return s + gap
	}
	var sb strings.Builder
	row := func(cells []string) {
		sb.WriteString("|")
		for i := range headers {
			c := ""
			if i < len(cells) {
				c = cells[i]
			}
			sb.WriteString(" " + pad(c, i) + " |")
		}
		sb.WriteString("\n")
	}
	row(headers)
	sb.WriteString("|")
	for i := range headers {
		if i < len(right) && right[i] {
			sb.WriteString(strings.Repeat("-", w[i]+1) + ":|")
		} else {
			sb.WriteString(strings.Repeat("-", w[i]+2) + "|")
		}
	}
	sb.WriteString("\n")
	for _, r := range rows {
		row(r)
	}
	return sb.String()
}

// itemRows lays the entries out as a table. The KEY and MIME columns are there
// only when some entry has one: a blob with neither lists as it always did, and
// a key-only entry (a template, a nested blob, a patch's) is no longer nameless.
func itemRows(items []mskblob.Item) ([]string, [][]string, []bool) {
	headers := []string{"URL", "SIZE", "CRC32", "TYPE", "FILENAME"}
	right := []bool{false, true, false, false, false}
	withKey := slices.ContainsFunc(items, func(e mskblob.Item) bool { return e.Key != "" })
	if withKey {
		headers = slices.Insert(headers, 1, "KEY")
		right = slices.Insert(right, 1, false)
	}
	withMime := slices.ContainsFunc(items, func(e mskblob.Item) bool { return e.Mime != "" })
	if withMime {
		headers = append(headers, "MIME")
		right = append(right, false)
	}
	rows := make([][]string, len(items))
	for i, e := range items {
		rows[i] = []string{
			e.URL,
			fmt.Sprintf("%d", e.Size),
			fmt.Sprintf("0x%08X", e.CRC32),
			e.RestType.Names(),
			e.Filename,
		}
		if withKey {
			rows[i] = slices.Insert(rows[i], 1, e.Key)
		}
		if withMime {
			rows[i] = append(rows[i], e.Mime)
		}
	}
	return headers, rows, right
}

// renderMarkdown is the default view: a header section plus the items table.
func renderMarkdown(h mskblob.Header, items []mskblob.Item) string {
	var sb strings.Builder
	sb.WriteString("## blob\n\n")
	fmt.Fprintf(&sb, "- id: `%s`\n", h.ID)
	fmt.Fprintf(&sb, "- version: %d\n", h.Version)
	fmt.Fprintf(&sb, "- entries: %d\n", h.Count)
	fmt.Fprintf(&sb, "- nocase: %v\n", h.NoCase)
	if !h.Time.IsZero() { // only a blob that carries a date shows one
		fmt.Fprintf(&sb, "- time: %s\n", h.Time.Format(time.RFC3339))
	}
	fmt.Fprintf(&sb, "- dataCRC: %#08x\n", h.DataCRC32)
	fmt.Fprintf(&sb, "- data: %d bytes\n\n", h.DataSize)
	sb.WriteString("## items\n\n")
	sb.WriteString(renderTable(itemRows(items)))
	return sb.String()
}

func cmdInfo(args []string) error {
	if len(args) == 0 {
		fmt.Println("usage: mskblob info -blob <file.blob> [-short]\n\n" +
			"Prints the blob header: id, version, entries, nocase, data CRC and data size,\n" +
			"and the blob's time when it carries one.\n" +
			"-short prints a one-line summary.\n\n" +
			remoteHelp)
		return nil
	}
	fs := flag.NewFlagSet("info", flag.ContinueOnError)
	blob := fs.String("blob", "", "the .blob file to read")
	short := fs.Bool("short", false, "one-line summary: id, entries, data size")
	remote := remoteFlags(fs)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *blob == "" {
		return missingFlag("info", "-blob <file.blob>")
	}
	h, err := readHeader(*blob, *remote)
	if err != nil {
		return fmt.Errorf("info: cannot read blob %q: %w", *blob, err)
	}
	if *short {
		fmt.Printf("%s  %d entries  %d bytes  nocase=%v\n", h.ID, h.Count, h.DataSize, h.NoCase)
		return nil
	}
	fmt.Printf("blob:    %s\n", *blob)
	fmt.Printf("version: %d\n", h.Version)
	fmt.Printf("id:      %s\n", h.ID)
	fmt.Printf("entries: %d\n", h.Count)
	fmt.Printf("nocase:  %v\n", h.NoCase)
	if !h.Time.IsZero() {
		fmt.Printf("time:    %s\n", h.Time.Format(time.RFC3339))
	}
	fmt.Printf("dataCRC: %#08x\n", h.DataCRC32)
	fmt.Printf("data:    %d bytes\n", h.DataSize)
	return nil
}

// cmdListing implements `list`: the header section plus the items, as a markdown
// document (default), JSON, or written to a file.
func cmdListing(args []string) error {
	if len(args) == 0 {
		fmt.Println("usage: mskblob list -blob <file.blob> [-md | -json] [-o file]\n\n" +
			"Prints the blob header plus its entries. Format is markdown (default) or JSON\n" +
			"with -json; -o writes to that file instead of stdout (as `manifest -o` does).\n\n" +
			remoteHelp)
		return nil
	}
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	blob := fs.String("blob", "", "the .blob file to read")
	out := fs.String("o", "", "write output to this file instead of stdout")
	asJSON := fs.Bool("json", false, "emit JSON instead of the markdown table")
	asMD := fs.Bool("md", false, "emit the markdown table (the default; explicit for clarity)")
	remote := remoteFlags(fs)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *blob == "" {
		return missingFlag("list", "-blob <file.blob>")
	}
	if *asJSON && *asMD {
		return fmt.Errorf("list: -md and -json are mutually exclusive")
	}
	b, err := openBlob(*blob, *remote)
	if err != nil {
		return fmt.Errorf("list: cannot open blob %q: %w", *blob, err)
	}
	defer b.Close()
	m := b.Manifest()

	if *asJSON {
		if *out != "" {
			return writeJSONFile(*out, m)
		}
		return printJSON(m)
	}
	md := renderMarkdown(b.Header(), m.Items)
	if *out != "" {
		return writeTextFile(*out, md)
	}
	fmt.Print(md)
	return nil
}

// cmdManifest scans a directory and emits a JSON manifest with the declarative
// flags spelled out (url, src, key, filename, restype = static), so it can be
// reviewed and tweaked by hand before `create`. src is written relative to
// -base (default: the scanned dir). The scan itself is Manifest.AddFolder.
func cmdManifest(args []string) error {
	if len(args) == 0 {
		fmt.Println("usage: mskblob manifest -dir <dir> [-o file.json] [-base dir] [-include globs] [-exclude globs] [-recurse] [-nocase] [-mime rules.json]\n\n" +
			"Scans -dir into a JSON manifest (header + items) you can edit before `create`.\n" +
			"Not recursive unless -recurse; -include/-exclude are comma-separated globs on the\n" +
			"file name; -base writes src paths relative to that dir (default: the scanned dir).\n" +
			"-mime names a JSON file of [{\"mask\": \"*.woff2\", \"mime\": \"font/woff2\"}] rules: the first\n" +
			"mask matching a file name sets that entry's mime; a file no rule matches gets none.")
		return nil
	}
	fset := flag.NewFlagSet("manifest", flag.ContinueOnError)
	dir := fset.String("dir", "", "directory to scan")
	outFile := fset.String("o", "", "write the manifest JSON to this file (default: stdout)")
	base := fset.String("base", "", "write src paths relative to this directory (default: the scanned dir)")
	include := fset.String("include", "*", "comma-separated globs to include (matched on the file name)")
	exclude := fset.String("exclude", "", "comma-separated globs to exclude (matched on the file name)")
	recurse := fset.Bool("recurse", false, "descend into subdirectories")
	nocase := fset.Bool("nocase", false, "case-insensitive include/exclude matching; also marks the blob case-insensitive")
	mimeFile := fset.String("mime", "", `JSON file of [{"mask": glob, "mime": type}] rules: the first mask matching a file name sets that entry's mime`)
	if err := parseFlags(fset, args); err != nil {
		return err
	}
	if *dir == "" {
		return missingFlag("manifest", "-dir <dir>")
	}
	// The header is always present: id is left empty (create assigns the guid, or
	// you pin it by hand), count and nocase are filled. version/dataCRC are unknown
	// until the blob is built.
	m := mskblob.NewManifest("")
	m.NoCase = *nocase
	n, err := m.AddFolder(*dir, mskblob.FolderOptions{
		Recurse: *recurse, Include: *include, Exclude: *exclude, Base: *base, NoCase: *nocase,
	})
	if err != nil {
		return fmt.Errorf("manifest: scanning %q: %w", *dir, err)
	}
	if n == 0 {
		return fmt.Errorf("manifest: no files under %q matched (include=%q, exclude=%q, recurse=%v, nocase=%v)", *dir, *include, *exclude, *recurse, *nocase)
	}
	m.Count = uint32(n)
	if *mimeFile != "" {
		rules, err := loadMimeRules(*mimeFile)
		if err != nil {
			return fmt.Errorf("manifest: %w", err)
		}
		applyMimeRules(m.Items, rules, *nocase)
	}
	if *nocase {
		if dups := foldDuplicates(m.Items); len(dups) > 0 {
			fmt.Fprintf(os.Stderr, "warning: %d case-insensitive URL collision(s) — a -nocase blob cannot hold both; fix before `create`:\n", len(dups))
			for _, g := range dups {
				fmt.Fprintf(os.Stderr, "  %s\n", strings.Join(g, "  ==  "))
			}
		}
	}
	// To stderr, so it never corrupts JSON written to stdout.
	fmt.Fprintf(os.Stderr, "scanned %d files in %s\n", n, took(started))
	if *outFile != "" {
		return writeJSONFile(*outFile, m)
	}
	return printJSON(m)
}

// mimeRule is one line of the file `manifest -mime` reads: the Content-Type to
// declare on every scanned file whose name matches the glob.
type mimeRule struct {
	Mask string `json:"mask"`
	Mime string `json:"mime"`
}

// loadMimeRules reads and checks a rules file, so a bad one stops the scan
// instead of producing a manifest that only fails later, at `create`.
func loadMimeRules(file string) ([]mimeRule, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("reading mime rules: %w", err)
	}
	var rules []mimeRule
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rules); err != nil {
		return nil, fmt.Errorf("mime rules %s: %w (want [{\"mask\": glob, \"mime\": type}, ...])", file, err)
	}
	for i, r := range rules {
		if r.Mask == "" || r.Mime == "" {
			return nil, fmt.Errorf("mime rules %s: rule %d needs both \"mask\" and \"mime\"", file, i)
		}
		if _, err := path.Match(r.Mask, ""); err != nil {
			return nil, fmt.Errorf("mime rules %s: rule %d: bad mask %q", file, i, r.Mask)
		}
		if strings.ContainsFunc(r.Mime, func(c rune) bool { return c < 0x20 || c == 0x7f }) {
			return nil, fmt.Errorf("mime rules %s: rule %d: control character in mime %q", file, i, r.Mime)
		}
	}
	return rules, nil
}

// applyMimeRules declares a mime on each item whose file name matches a rule;
// rules are tried in order and the first match wins. Like -include/-exclude, the
// mask is matched on the file name alone and, with nocase, case-insensitively.
func applyMimeRules(items []mskblob.Item, rules []mimeRule, nocase bool) {
	for i := range items {
		name := path.Base(items[i].URL)
		if nocase {
			name = strings.ToLower(name)
		}
		for _, r := range rules {
			mask := r.Mask
			if nocase {
				mask = strings.ToLower(mask)
			}
			if ok, _ := path.Match(mask, name); ok {
				items[i].Mime = r.Mime
				break
			}
		}
	}
}

func cmdCreate(args []string) error {
	if len(args) == 0 {
		fmt.Println("usage: mskblob create -manifest <file> -out <out.blob|s3://id/key> [-dir srcdir] [-id guid] [-time t] [-base dir]\n" +
			"                      [-nocase] [-strict] [-skip-unchanged] [-parallel n] [-credentials file]\n" +
			"       mskblob create -jobs <file> [-force] [-parallel n] [-credentials file]\n\n" +
			"Builds a blob from a manifest: a JSON {id?, nocase?, time?, items:[{url, src, [key], [filename], [restype], [mime]}]},\n" +
			"a bare [..] items array, or a text list of \"<url>\\t<src>\" lines. Relative src paths resolve\n" +
			"against -base (default: the manifest's dir). -dir supplies the source files for items that have\n" +
			"no src (e.g. a manifest from `list -json`): each src becomes <dir>/<url>. The guid is the\n" +
			"manifest's id, else -id, else fresh. With -skip-unchanged the build is a no-op (no source file\n" +
			"is read) when the output already exists with the pinned id.\n" +
			"The blob carries a date only when one is given: -time, else the manifest's \"time\". It is\n" +
			"RFC 3339 (2006-01-02T15:04:05Z), stored to the second; -time now takes the clock. With\n" +
			"neither, the blob has no date — the same manifest then always gives the same bytes.\n\n" +
			"-out may also be s3://id/key: the blob goes to the store as it is made, in parts, with no\n" +
			"file in between; the store shows it whole or not at all. Its parts go 16 at once: -parallel\n" +
			"says another number, 1 to 32, each one taking 16 MiB of memory more.\n\n" +
			"create -jobs <file> packs whole folders instead, each into its own blob, one after another:\n" +
			"  {\"credentials\": \"creds.json\", \"nocase\": true, \"recurse\": true, \"log\": \"jobs.csv\",\n" +
			"   \"jobs\": [{\"folder\": \"data/2401\", \"out\": \"s3://id/2401.blob\"}]}\n" +
			"Every file of the folder goes in, under its name; folders inside it do not. \"nocase\" (optional)\n" +
			"makes the blobs case-insensitive, \"recurse\" packs the folders inside too, \"parallel\" is\n" +
			"-parallel said in the file, and \"log\" names a file that gets a line per job (files, bytes,\n" +
			"times, speed) to count with. \"resume\" names a file that remembers the uploads that were cut,\n" +
			"so that the next run goes on with them and sends only the parts the store lacks; until then\n" +
			"those parts stay in the store. It remembers the blobs that were finished too, and the next\n" +
			"run leaves alone those still there with the id they were given: -force makes them again.\n" +
			"A job that fails\n" +
			"does not stop the rest, and the ones that failed are listed at the end. The folders are only read.\n\n" +
			remoteHelp)
		return nil
	}
	fs := flag.NewFlagSet("create", flag.ContinueOnError)
	when := fs.String("time", "", "the blob's date, RFC 3339 (2006-01-02T15:04:05Z) or \"now\" (overrides the manifest's time; default: none)")
	manifest := fs.String("manifest", "", "manifest to build from (JSON or text list)")
	outBlob := fs.String("out", "", "output .blob file to write")
	dir := fs.String("dir", "", "source dir: fill each item's src as <dir>/<url> when the manifest has none")
	id := fs.String("id", "", "blob guid to stamp (default: the manifest's id, else a fresh GUID)")
	base := fs.String("base", "", "resolve relative src paths against this dir (default: the manifest's dir)")
	nocase := fs.Bool("nocase", false, "force the blob case-insensitive (overrides the manifest's nocase)")
	strict := fs.Bool("strict", false, "fail (instead of warn) if the rebuilt data CRC differs from the manifest's dataCRC32")
	jobs := fs.String("jobs", "", "JSON file of folders to pack, each into its own blob: see the help")
	force := fs.Bool("force", false, "with -jobs and a \"resume\" file: make again the blobs a run before this one already made")
	skipUnchanged := fs.Bool("skip-unchanged", false, "skip the whole build (don't read or pack any source file) when the output blob already exists with the pinned id; requires a pinned id (-id or the manifest's id)")
	remote := remoteFlags(fs)
	parallelFlag(fs, remote)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if _, err := remote.sending(); err != nil {
		return fmt.Errorf("create: %w", err)
	}
	if *jobs != "" {
		if *manifest != "" || *outBlob != "" {
			return errors.New("create: -jobs takes the folders and the outputs from its file: give it without -manifest and -out")
		}
		return runJobs(*jobs, *remote, *force)
	}
	if *force {
		return errors.New("create: -force is for -jobs, whose blobs may be left alone when already made: -manifest always makes its blob")
	}
	if *manifest == "" {
		return missingFlag("create", "-manifest <file>")
	}
	if *outBlob == "" {
		return missingFlag("create", "-out <out.blob>")
	}
	if isRemote(*outBlob) { // before building anything
		if _, _, _, err := locate(*outBlob, *remote); err != nil {
			return fmt.Errorf("create: %w", err)
		}
	}
	m, err := readManifest(*manifest, *base, *dir)
	if err != nil {
		return fmt.Errorf("create: %w", err)
	}
	if len(m.Items) == 0 {
		return fmt.Errorf("create: manifest %q has no items to pack", *manifest)
	}
	wantID := *id
	if wantID == "" {
		wantID = m.ID
	}
	wantTime := m.Time // the manifest's, unless -time forces another
	if *when != "" {
		if wantTime, err = parseTimeFlag(*when); err != nil {
			return fmt.Errorf("create: %w", err)
		}
	}
	// -skip-unchanged delegates to mskblob.Write (Options.SkipUnchanged): with a pinned
	// id, an output blob already carrying that id holds the same bytes by contract, so the
	// pack is skipped and no source file is read. Without a pinned id there is no stable id
	// to compare, so warn and let the normal build run. The pre-read here only decides the
	// "skipped" vs "created" message; Write performs the actual skip.
	willSkip := false
	if *skipUnchanged {
		if wantID == "" {
			fmt.Fprintln(os.Stderr, "warning: -skip-unchanged needs a pinned id (-id or the manifest's id); building normally")
		} else if isRemote(*outBlob) {
			id, err := remoteID(*outBlob, *remote)
			if err != nil {
				return fmt.Errorf("create: -skip-unchanged cannot tell what %q holds: %w", *outBlob, err)
			}
			if id == wantID {
				fmt.Printf("skipped %s: already at id %s — %s\n", *outBlob, id, took(started))
				return nil
			}
		} else if h, herr := mskblob.ReadHeader(*outBlob); herr == nil && h.ID == wantID {
			willSkip = true
		}
	}
	// When an id is pinned the blob claims a stable identity, so the content should
	// be verifiable. A recorded data CRC that the rebuild doesn't match — or no CRC
	// at all to check against — is a warning (or an error with -strict). With an
	// auto-generated id every build is a new identity, so there is nothing to check.
	expectedCRC := m.DataCRC32 // from the manifest, if it carried one (e.g. list -json)
	verify := func(gotID string, crc uint32, where string) error {
		if wantID == "" {
			return nil
		}
		var msg string
		if expectedCRC == 0 {
			msg = fmt.Sprintf("id %q is pinned but the manifest has no dataCRC32 — the content can't be verified to match this id", gotID)
		} else if crc != expectedCRC {
			msg = fmt.Sprintf("data CRC changed: manifest recorded 0x%08X, rebuilt blob is 0x%08X — same id %q but the content differs", expectedCRC, crc, gotID)
		}
		if msg != "" {
			if *strict {
				return fmt.Errorf("create: %s (%s)", msg, where)
			}
			fmt.Fprintf(os.Stderr, "warning: %s\n", msg)
		}
		return nil
	}
	opts := mskblob.Options{ID: wantID, NoCase: m.NoCase || *nocase, SkipUnchanged: *skipUnchanged, Time: wantTime}
	// A blob for a store goes there as it is made, with no file in between; the
	// store keeps what it had unless everything, -strict included, goes well.
	if isRemote(*outBlob) {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		h, _, err := storeBlob(ctx, *outBlob, *remote, m.Items, opts, func(h mskblob.Header) error {
			return verify(h.ID, h.DataCRC32, "nothing was uploaded")
		})
		if err != nil {
			var refused strictError
			if errors.As(err, &refused) {
				return refused.error
			}
			return fmt.Errorf("create: writing blob %q: %w", *outBlob, err)
		}
		fmt.Printf("created %s with %d items (id %s, nocase %v) in %s\n", *outBlob, len(m.Items), h.ID, opts.NoCase, took(started))
		return nil
	}
	gotID, err := mskblob.Write(*outBlob, m.Items, opts)
	if err != nil {
		return fmt.Errorf("create: writing blob %q: %w", *outBlob, err)
	}
	if willSkip {
		fmt.Printf("skipped %s: already at id %s — %s\n", *outBlob, gotID, took(started))
		return nil
	}
	crc := expectedCRC // a header that cannot be read is not a CRC that changed
	if h, herr := mskblob.ReadHeader(*outBlob); herr == nil {
		crc = h.DataCRC32
	}
	if err := verify(gotID, crc, "blob written to "+*outBlob); err != nil {
		return err
	}
	fmt.Printf("created %s with %d items (id %s, nocase %v) in %s\n", *outBlob, len(m.Items), gotID, opts.NoCase, took(started))
	return nil
}

// parseTimeFlag reads create's -time: an RFC 3339 date, or "now" for the clock.
// Either way it comes back in UTC and to the second, which is what a blob stores.
func parseTimeFlag(s string) (time.Time, error) {
	if strings.EqualFold(s, "now") {
		return time.Now().UTC().Truncate(time.Second), nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("-time %q is neither RFC 3339 (like 2006-01-02T15:04:05Z) nor \"now\"", s)
	}
	return t.UTC().Truncate(time.Second), nil
}

func cmdDiff(args []string) error {
	if len(args) == 0 {
		fmt.Println("usage: mskblob diff -from <old.blob> -to <new.blob> -out <patch.blob> [-id guid]\n\n" +
			"Writes the patch that turns the old blob into the new one: an ordinary blob holding the\n" +
			"entries of the new blob whose bytes the old one lacks, plus a control entry naming both\n" +
			"(guid and sha256) and describing every entry of the new blob. Entries are matched by\n" +
			"content (crc32 + size), so one that only changed its url, key or flags is not carried;\n" +
			"one that changed a single byte is carried whole. The patch's own guid is -id, else fresh.")
		return nil
	}
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	from := fs.String("from", "", "the old blob")
	to := fs.String("to", "", "the new blob")
	out := fs.String("out", "", "output patch .blob to write")
	id := fs.String("id", "", "guid to stamp on the patch (default: a fresh GUID)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *from == "" {
		return missingFlag("diff", "-from <old.blob>")
	}
	if *to == "" {
		return missingFlag("diff", "-to <new.blob>")
	}
	if *out == "" {
		return missingFlag("diff", "-out <patch.blob>")
	}
	for _, f := range [][2]string{{"-from", *from}, {"-to", *to}, {"-out", *out}} {
		if err := localOnly("diff", f[0], f[1]); err != nil {
			return err
		}
	}
	gotID, err := mskpatch.Diff(*from, *to, *out, mskpatch.Options{ID: *id})
	if err != nil {
		return fmt.Errorf("diff: %w", err)
	}
	fmt.Printf("created patch %s (id %s) in %s\n", *out, gotID, took(started))
	return nil
}

func cmdPatch(args []string) error {
	if len(args) == 0 {
		fmt.Println("usage: mskblob patch -from <old.blob> -diff <patch.blob> -out <new.blob>\n\n" +
			"Rebuilds the new blob, byte for byte, from the old one and a patch written by `diff`.\n" +
			"The old blob must be the one the patch was made from (guid and sha256), and the result\n" +
			"must match the new blob's sha256; otherwise the command fails and -out is left as it was.")
		return nil
	}
	fs := flag.NewFlagSet("patch", flag.ContinueOnError)
	from := fs.String("from", "", "the old blob")
	diff := fs.String("diff", "", "the patch .blob written by diff")
	out := fs.String("out", "", "output .blob to write: the new blob")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *from == "" {
		return missingFlag("patch", "-from <old.blob>")
	}
	if *diff == "" {
		return missingFlag("patch", "-diff <patch.blob>")
	}
	if *out == "" {
		return missingFlag("patch", "-out <new.blob>")
	}
	for _, f := range [][2]string{{"-from", *from}, {"-diff", *diff}, {"-out", *out}} {
		if err := localOnly("patch", f[0], f[1]); err != nil {
			return err
		}
	}
	if err := mskpatch.Apply(*from, *diff, *out); err != nil {
		return fmt.Errorf("patch: %w", err)
	}
	h, err := mskblob.ReadHeader(*out)
	if err != nil {
		return fmt.Errorf("patch: %w", err)
	}
	fmt.Printf("created %s with %d items (id %s) in %s\n", *out, h.Count, h.ID, took(started))
	return nil
}

// took formats elapsed time since t, rounded for readability.
func took(t time.Time) time.Duration {
	d := time.Since(t)
	if d < time.Second {
		return d.Round(time.Millisecond)
	}
	return d.Round(10 * time.Millisecond)
}

// readManifest loads a manifest: JSON ({id, items} or a bare array) or a text
// list. Relative src paths are resolved against baseOverride, or the manifest's
// own directory. When an item has no src and dirOverride is set, its src is filled
// in as <dirOverride>/<url> — letting a blob-derived manifest (e.g. from `list
// -json`, which carries no src) be rebuilt by pointing at the source files.
func readManifest(path, baseOverride, dirOverride string) (mskblob.Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return mskblob.Manifest{}, fmt.Errorf("cannot read manifest %q: %w", path, err)
	}
	var m mskblob.Manifest
	if strings.EqualFold(filepath.Ext(path), ".json") {
		if t := bytes.TrimLeft(data, " \t\r\n"); len(t) > 0 && t[0] == '[' {
			if err := json.Unmarshal(data, &m.Items); err != nil {
				return mskblob.Manifest{}, fmt.Errorf("parsing JSON manifest: %w", err)
			}
		} else if err := json.Unmarshal(data, &m); err != nil {
			return mskblob.Manifest{}, fmt.Errorf("parsing JSON manifest: %w", err)
		}
	} else {
		m.Items = parseListManifest(data)
	}

	base := baseOverride
	if base == "" {
		base = filepath.Dir(path)
	}
	for i := range m.Items {
		if m.Items[i].URL == "" && m.Items[i].Key == "" {
			return mskblob.Manifest{}, fmt.Errorf("manifest item %d needs a \"url\" and/or \"key\"", i)
		}
		// Fill src from -dir when the manifest doesn't carry one (e.g. list -json).
		if m.Items[i].Src == "" && dirOverride != "" {
			name := m.Items[i].URL
			if name == "" {
				name = m.Items[i].Filename
			}
			m.Items[i].Src = filepath.Join(dirOverride, filepath.FromSlash(name))
		}
		if m.Items[i].Src == "" {
			return mskblob.Manifest{}, fmt.Errorf("manifest item %d (url %q) has no \"src\" — the file to read.\n"+
				"This looks like a manifest from `mskblob list -json` of an existing blob, where the\n"+
				"bytes live inside the blob, so there is no src to build from. Either:\n"+
				"  - point at the source files: `mskblob create -manifest <this> -dir <srcdir> -out <blob>`\n"+
				"    (each src becomes <srcdir>/<url>), or\n"+
				"  - rebuild from a scan manifest: `mskblob manifest -dir <dir>`, or\n"+
				"  - round-trip the blob: `mskblob dump -blob <blob> -baseout <dir>` then create from there.", i, m.Items[i].URL)
		}
		if m.Items[i].Filename == "" {
			m.Items[i].Filename = m.Items[i].URL
		}
		if m.Items[i].RestType == 0 {
			m.Items[i].RestType = mskblob.Static
		}
		if !filepath.IsAbs(m.Items[i].Src) {
			m.Items[i].Src = filepath.Join(base, filepath.FromSlash(m.Items[i].Src))
		}
	}
	return m, nil
}

// parseListManifest reads a plain list: one "<url>\t<src>" per line, or just
// "<src>" (then url = src). Blank lines and #-comments are ignored.
func parseListManifest(data []byte) []mskblob.Item {
	var items []mskblob.Item
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		url, src := line, line
		if u, s, ok := strings.Cut(line, "\t"); ok {
			url, src = strings.TrimSpace(u), strings.TrimSpace(s)
		}
		url = filepath.ToSlash(url)
		items = append(items, mskblob.Item{
			Key: "/" + url, URL: url, Filename: url, RestType: mskblob.Static, Src: src,
		})
	}
	return items
}

// dumpRel is the on-disk subpath for an entry: its url (or key when url-less, as a
// nested blob or a template is), cleaned into a relative path. Both extraction
// modes lay files out with it, so they agree on where an entry lands.
func dumpRel(it *mskblob.Item) string {
	s := it.URL
	if s == "" {
		s = it.Key
	}
	if s = strings.TrimPrefix(s, "/"); s == "" {
		return ""
	}
	return filepath.Clean(filepath.FromSlash(s))
}

// unsafeRel reports whether a subpath cannot be written under a base dir: empty
// (it would be the dir itself), absolute, or climbing out of it.
func unsafeRel(rel string) bool {
	return rel == "" || rel == ".." || filepath.IsAbs(rel) ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// entryName is what to call an entry in a message: its url, or its key when it has
// no url.
func entryName(it *mskblob.Item) string {
	if it.URL != "" {
		return it.URL
	}
	return it.Key
}

// isDirLike reports whether p should be treated as a directory destination: it ends
// in a path separator, or it already exists as a directory.
func isDirLike(p string) bool {
	if strings.HasSuffix(p, "/") || strings.HasSuffix(p, string(os.PathSeparator)) {
		return true
	}
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

func cmdDump(args []string) error {
	if len(args) == 0 {
		fmt.Println("usage: mskblob dump -blob <file.blob> -baseout <dir> [-manifest file]\n" +
			"       mskblob dump -blob <file.blob> -file <key> (-baseout <dir> | -out <file> | -stdout)\n\n" +
			"Full mode extracts every entry under -baseout (and, with -manifest <file>, the\n" +
			"round-trippable manifest). Single mode (-file <key>) extracts just the entry with\n" +
			"that key, to exactly one destination: -baseout <dir> (kept at its subpath),\n" +
			"-out <file> (a path, or a dir if it ends in a separator), or -stdout.\n\n" +
			remoteHelp)
		return nil
	}
	fs := flag.NewFlagSet("dump", flag.ContinueOnError)
	blob := fs.String("blob", "", "the .blob file to extract")
	dst := fs.String("baseout", "", "full mode: base directory the entries are extracted into")
	manifestFile := fs.String("manifest", "", "full mode: also write the round-trippable manifest JSON to this file")
	file := fs.String("file", "", "single-entry mode: extract only the entry with this key")
	outFile := fs.String("out", "", "single-entry mode: write that entry's bytes to this file")
	toStdout := fs.Bool("stdout", false, "single-entry mode: write that entry's bytes to stdout")
	remote := remoteFlags(fs)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *blob == "" {
		return missingFlag("dump", "-blob <file.blob>")
	}
	b, err := openBlob(*blob, *remote)
	if err != nil {
		return fmt.Errorf("dump: cannot open blob %q: %w", *blob, err)
	}
	defer b.Close()

	// Single-entry mode: -file <key> extracts just that one entry. Its destination is
	// exactly one of -baseout (under the dir, keeping the entry's subpath), -out (a
	// file path, or a dir if it ends in a separator / is one), or -stdout.
	if *file != "" {
		if *manifestFile != "" {
			return fmt.Errorf("dump: -manifest is for full extraction, not with -file")
		}
		n := 0
		for _, set := range []bool{*dst != "", *outFile != "", *toStdout} {
			if set {
				n++
			}
		}
		if n != 1 {
			return fmt.Errorf("dump: with -file choose one destination: -baseout <dir>, -out <file>, or -stdout")
		}
		it := b.GetByKey(*file)
		if it == nil {
			return fmt.Errorf("dump: no entry with key %q in %q", *file, *blob)
		}
		data, err := b.Bytes(it)
		if err != nil {
			return fmt.Errorf("dump: reading entry %q: %w", *file, err)
		}
		if *toStdout {
			_, err := os.Stdout.Write(data)
			return err
		}
		rel := dumpRel(it)
		var p string
		switch {
		case *dst != "": // under the base dir, preserving the entry's subpath
			if unsafeRel(rel) {
				return fmt.Errorf("dump: refusing unsafe entry path for %q (would escape %q)", *file, *dst)
			}
			p = filepath.Join(*dst, rel)
		default: // -out: a file path, or a directory if it ends in a separator / already is one
			p = *outFile
			if isDirLike(*outFile) {
				if unsafeRel(rel) {
					return fmt.Errorf("dump: entry %q has no name to append to the directory %q; give -out a file path", *file, *outFile)
				}
				p = filepath.Join(*outFile, filepath.Base(rel))
			}
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "extracted %q -> %s in %s\n", *file, p, took(started))
		return nil
	}

	// Full mode: extract every entry under -baseout.
	if *outFile != "" || *toStdout {
		return fmt.Errorf("dump: -out/-stdout apply only with -file (single-entry mode)")
	}
	if *dst == "" {
		return missingFlag("dump", "-baseout <dir>")
	}
	if err := os.MkdirAll(*dst, 0o755); err != nil {
		return fmt.Errorf("dump: cannot create output dir %q: %w", *dst, err)
	}

	items := sortedItems(b)
	manifestItems := make([]mskblob.Item, 0, len(items))
	for _, it := range items {
		data, err := b.Bytes(&it)
		if err != nil {
			return fmt.Errorf("dump: reading entry %q: %w", entryName(&it), err)
		}
		// Key-only entries (a template, a nested blob) land at their key: taking the
		// url alone would leave them with no name and write over the base dir itself.
		rel := dumpRel(&it)
		if unsafeRel(rel) {
			return fmt.Errorf("dump: refusing unsafe entry path %q (would escape %q)", entryName(&it), *dst)
		}
		p := filepath.Join(*dst, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			return err
		}
		// the manifest's src points at the file just written (relative to dst)
		mi := it
		mi.Src = filepath.ToSlash(rel)
		manifestItems = append(manifestItems, mi)
	}

	// The manifest is written only on request (-manifest file); by default dump
	// extracts just the asset files. Its src points at the just-extracted files, so
	// `create -manifest <file>` round-trips the blob.
	if *manifestFile != "" {
		manifest := b.Manifest()
		manifest.Items = manifestItems
		if err := writeJSONFile(*manifestFile, manifest); err != nil {
			return err
		}
	}
	fmt.Printf("dumped %d entries -> %s in %s\n", len(items), *dst, took(started))
	return nil
}

// serveConfig is the JSON that drives `mskblob serve`: a web server mounting one
// or more blobs, each under its own base. Variables live at two levels — global
// and per-blob — and merge (the blob's win) for template rendering.
//
// A blob nested inside a file is served by naming it: internal_path lists the keys
// to descend through, outermost first. It is an array rather than one string
// because keys may themselves contain slashes.
type serveConfig struct {
	Addr    string         `json:"addr"`
	TLS     *tlsConfig     `json:"tls"`
	Vars    map[string]any `json:"vars"`    // global template variables
	Headers []headerKV     `json:"headers"` // extra headers added to every response
	Blobs   []blobMount    `json:"blobs"`

	credentials string // -credentials: where the ids of s3:// mounts are looked up; not part of the JSON
}

// tlsConfig turns HTTPS on. Where cert and key point depends on who loaded the
// configuration: paths on disk when it came from a file (-config), keys of entries
// of the blob itself — under /mskblob/, flagged "auto,nomux" — when the blob
// carried it (-auto). The key may be an encrypted PKCS#8; its password is never
// here, only where to find it.
type tlsConfig struct {
	Cert         string `json:"cert"`
	Key          string `json:"key"`
	PasswordFile string `json:"password_file"` // file holding the key's password; wins over password_env
	PasswordEnv  string `json:"password_env"`  // name of the environment variable holding it
}

type headerKV struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type blobMount struct {
	File         string         `json:"file"`          // a path or s3://id/key; empty only inside a blob (serve -auto): that same blob
	InternalPath []string       `json:"internal_path"` // optional: keys to descend through, one nested blob each; empty = the file itself
	Base         string         `json:"base"`
	ID           string         `json:"id"`      // optional: verified on load, against the blob finally mounted
	Vars         map[string]any `json:"vars"`    // per-blob variables (override the global ones)
	Headers      []headerKV     `json:"headers"` // per-blob extra headers (override the global ones)

	// What to try when the requested URL is not an entry. Both are off unless
	// declared: a mount that names neither serves exact matches only.
	RemoveExtensions []string `json:"remove_extensions"` // "/about" or "/about/" also finds "about" + each of these, in order
	DefaultDocument  []string `json:"default_document"`  // "/" or "/docs/" also finds each of these inside the folder, in order

	// Send the blob's own date as Last-Modified with its static entries. Off
	// unless declared, and nothing is sent for a blob that carries no date.
	LastModified bool `json:"last_modified"`
}

// cmdServe runs the web server described by a JSON config: it mounts every blob
// as a sub-mux under its base, streams static entries lazily, renders template
// entries with the merged (global + per-blob) variables, and adds the configured
// extra headers to every response. Serves over TLS when tls.cert/tls.key are set.
func cmdServe(args []string) error {
	if len(args) == 0 {
		fmt.Println("usage: mskblob serve -config <config.json>\n" +
			"       mskblob serve -auto <file.blob>\n\n" +
			"Serves one or more blobs over HTTP from a JSON config:\n" +
			`  {"addr":":8080","tls":{"cert":"","key":""},"vars":{},"headers":[{"name":"","value":""}],` + "\n" +
			`   "blobs":[{"file":"x.blob","base":"/","id":"","vars":{},"headers":[]}]}` + "\n" +
			"Static entries stream lazily; templates render with the merged (global+blob) vars.\n" +
			`To serve a blob nested in the file add "internal_path":["/key","/key2"]: the keys to` + "\n" +
			`descend through, outermost first. "id" then checks the blob finally mounted.` + "\n\n" +
			"-config: the config is the entry point and names the blobs to open.\n" +
			"-auto:   the blob is the entry point and carries its own config, in the entry with\n" +
			"         key " + autoConfigKey + ` flagged "nomux,auto". There an empty "file"` + "\n" +
			"         means that same blob. The two flags cannot be combined: nothing is merged.\n\n" +
			`Per mount, optional: "default_document":["index.html"] answers "/" and "/dir/";` + "\n" +
			`"remove_extensions":[".html"] answers "/about" with about.html. Off unless declared.` + "\n" +
			`HTTPS: "tls":{"cert":..,"key":..} are paths on disk with -config, and keys of entries` + "\n" +
			`under /mskblob/ flagged "auto,nomux" with -auto. An encrypted key (PKCS#8) takes its` + "\n" +
			`password from "password_file" or the variable named by "password_env".` + "\n\n" +
			`A "file" may be s3://id/key.` + "\n" +
			remoteHelp)
		return nil
	}
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	config := fs.String("config", "", "JSON config file describing the server and blobs")
	auto := fs.String("auto", "", "blob to serve from the configuration it carries inside")
	remote := remoteFlags(fs)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *config != "" && *auto != "" {
		return fmt.Errorf("serve: -config and -auto cannot be combined (nothing is merged): use -config to serve from "+
			"that file alone, or -auto to serve %q from the configuration it carries", *auto)
	}
	if *config == "" && *auto == "" {
		return missingFlag("serve", "-config <config.json> (or -auto <file.blob>)")
	}

	var (
		cfg    serveConfig
		self   *mskblob.Blob // -auto: the blob the configuration came out of
		origin string        // what to call the configuration in a message
	)
	if *auto != "" {
		b, err := openServedBlob(*auto, *remote)
		if err != nil {
			return fmt.Errorf("serve: opening blob %q: %w", *auto, err)
		}
		defer b.Close()
		if cfg, err = loadAutoConfig(b); err != nil {
			return fmt.Errorf("serve: blob %q: %w", *auto, err)
		}
		self, origin = b, fmt.Sprintf("the configuration inside %q", *auto)
	} else {
		raw, err := os.ReadFile(*config)
		if err != nil {
			return fmt.Errorf("serve: cannot read config %q: %w", *config, err)
		}
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return fmt.Errorf("serve: invalid JSON in config %q: %w", *config, err)
		}
		origin = fmt.Sprintf("config %q", *config)
	}
	if len(cfg.Blobs) == 0 {
		return fmt.Errorf("serve: %s lists no blobs (need at least one in \"blobs\")", origin)
	}

	cert, err := loadTLS(cfg.TLS, self)
	if err != nil {
		return fmt.Errorf("serve: %s: %w", origin, err)
	}

	cfg.credentials = remote.credentials
	mux, closeBlobs, err := mountBlobs(cfg, self, *auto)
	if err != nil {
		return err
	}
	defer closeBlobs()

	addr := cfg.Addr
	if addr == "" {
		addr = ":8080"
	}
	handler := withHeaders(mux, cfg.Headers)
	if cert != nil {
		fmt.Printf("serving HTTPS on %s\n", addr)
		srv := &http.Server{Addr: addr, Handler: handler, TLSConfig: &tls.Config{Certificates: []tls.Certificate{*cert}}}
		return srv.ListenAndServeTLS("", "") // the certificate is already loaded
	}
	fmt.Printf("serving HTTP on %s\n", addr)
	return http.ListenAndServe(addr, handler)
}

// autoConfigKey is where a blob carries its self-contained server configuration:
// the entry `serve -auto` looks for. A fixed, well-known name — the blob's
// autoexec.bat.
const autoConfigKey = "/mskblob/auto/site.json"

// loadAutoConfig reads the configuration a blob carries inside. The entry must be
// there and carry the attributes that make it one: flagged "auto", flagged "nomux"
// and with no url — a configuration that could be fetched over HTTP is refused
// rather than served from.
func loadAutoConfig(b *mskblob.Blob) (serveConfig, error) {
	var cfg serveConfig
	if b.GetByKey(autoConfigKey) == nil {
		return cfg, fmt.Errorf("it carries no configuration of its own (no entry with key %q)", autoConfigKey)
	}
	raw, err := readAutoEntry(b, autoConfigKey)
	if err != nil {
		return cfg, fmt.Errorf("it cannot be served from its own configuration: %w", err)
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return cfg, fmt.Errorf("invalid JSON in entry %q: %w", autoConfigKey, err)
	}
	return cfg, nil
}

// mountBlobs builds the mux of a serve config: every entry of cfg.Blobs mounted as
// a sub-mux under its base. A file listed by several entries — typically a
// container and the blobs nested in it — is opened once and shared. The returned
// func closes every file opened; on error they are already closed.
//
// self is the blob the configuration was read out of (serve -auto), nil when it
// came from a file: an entry with an empty "file" mounts self, and the caller, who
// opened it, closes it. selfName is what to call it in a message.
func mountBlobs(cfg serveConfig, self *mskblob.Blob, selfName string) (*http.ServeMux, func(), error) {
	roots := map[string]*mskblob.Blob{}
	closeAll := func() {
		for _, r := range roots {
			r.Close()
		}
	}
	mux := http.NewServeMux()
	for _, bm := range cfg.Blobs {
		base := bm.Base
		if base == "" {
			base = "/"
		}
		name := mountName(bm, selfName)
		b, err := openMount(roots, bm, self, cfg.credentials)
		if err != nil {
			closeAll()
			return nil, nil, fmt.Errorf("serve: loading blob %s (mounted at %s): %w", name, base, err)
		}
		// Parse the blob's template entries once, render them with merged vars.
		tmpls, err := parseBlobTemplates(b)
		if err != nil {
			closeAll()
			return nil, nil, fmt.Errorf("serve: blob %s: %w", name, err)
		}
		vars := mergeVars(cfg.Vars, bm.Vars)
		// The date of the blob finally mounted — a nested blob has its own.
		lastMod := ""
		if t := b.Header().Time; bm.LastModified && !t.IsZero() {
			lastMod = t.Format(http.TimeFormat)
		}
		mw := func(w http.ResponseWriter, r *http.Request, it *mskblob.Item) int {
			if it == nil {
				return mskblob.DispatchAuto // unknown → 404
			}
			if t := tmpls[it.URL]; t != nil {
				// Same order as the blob's own handler: a Content-Type already
				// set (the config's headers), the entry's mime, the default.
				if w.Header().Get("Content-Type") == "" {
					ct := it.Mime
					if ct == "" {
						ct = "text/html; charset=utf-8"
					}
					w.Header().Set("Content-Type", ct)
				}
				if err := t.Execute(w, vars); err != nil {
					return http.StatusInternalServerError
				}
				return mskblob.DispatchDone
			}
			// The handler serves with a Last-Modified it finds set; one from the
			// config's headers is left alone, like the Content-Type.
			if lastMod != "" && it.RestType&mskblob.Static != 0 && w.Header().Get("Last-Modified") == "" {
				w.Header().Set("Last-Modified", lastMod)
			}
			return mskblob.DispatchAuto // static → streamed by the blob
		}
		mux.Handle(base, withHeaders(withFallbacks(b.Handler(base, mw), b, base, bm), bm.Headers))
		fmt.Printf("mounted %s (%d entries, %d templates) at %s\n", name, b.Header().Count, len(tmpls), base)
	}
	return mux, closeAll, nil
}

// withFallbacks wraps a mount's handler with what the mount declares to try when
// the requested URL is not an entry (remove_extensions, default_document). The
// request goes on to h with its path rewritten to the entry found, so that entry
// is then served — or rendered, if it is a template — exactly as if it had been
// asked for by name. A mount that declares neither gets h back untouched.
func withFallbacks(h http.Handler, b *mskblob.Blob, base string, bm blobMount) http.Handler {
	exts := make([]string, 0, len(bm.RemoveExtensions))
	for _, e := range bm.RemoveExtensions {
		if e = strings.TrimSpace(e); e == "" || e == "." {
			continue
		}
		if !strings.HasPrefix(e, ".") {
			e = "." + e
		}
		exts = append(exts, e)
	}
	docs := make([]string, 0, len(bm.DefaultDocument))
	for _, d := range bm.DefaultDocument {
		if d = strings.TrimSpace(d); d != "" {
			docs = append(docs, d)
		}
	}
	if len(exts) == 0 && len(docs) == 0 {
		return h
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rel, ok := strings.CutPrefix(r.URL.Path, base); ok {
			if found := resolveURL(b, rel, exts, docs); found != rel {
				r2 := *r
				u := *r.URL
				u.Path, u.RawPath = base+found, ""
				r2.URL = &u
				r = &r2
			}
		}
		h.ServeHTTP(w, r)
	})
}

// resolveURL maps a requested URL (relative to the mount's base) to the URL of the
// entry that answers it. An entry by that exact URL always wins. Only when there
// is none are the declared alternatives tried, in this order, the first hit
// winning:
//
//  1. exts, when rel ends in "/" or its last segment has no extension: rel without
//     the trailing slash plus each extension — "about" and "about/" find
//     "about.html".
//  2. docs, when rel is empty or ends in "/": rel plus each name — "" finds
//     "index.html", "docs/" finds "docs/index.html".
//
// Nothing else is guessed: "docs" without its slash is not the folder, and what is
// not declared does not exist. An entry flagged nomux never counts — the handler
// would not route it. With no hit rel comes back unchanged, to be a 404.
func resolveURL(b *mskblob.Blob, rel string, exts, docs []string) string {
	routable := func(u string) bool {
		it := b.GetByURL(u)
		return it != nil && it.RestType&mskblob.Nomux == 0
	}
	if routable(rel) {
		return rel
	}
	folder := rel == "" || strings.HasSuffix(rel, "/")
	if stem := strings.TrimSuffix(rel, "/"); stem != "" && (folder || path.Ext(path.Base(stem)) == "") {
		for _, ext := range exts {
			if routable(stem + ext) {
				return stem + ext
			}
		}
	}
	if folder {
		for _, doc := range docs {
			if routable(rel + doc) {
				return rel + doc
			}
		}
	}
	return rel
}

// openMount resolves one config entry to the blob it serves: the file itself (or
// self, the blob the configuration came out of, when "file" is empty), or —
// with internal_path — the blob reached by descending through those keys, one
// nested blob per element. The descent is explicit: nothing is mounted that the
// config does not name. The id, when set, is checked against the blob finally
// mounted, not against the file that contains it.
func openMount(roots map[string]*mskblob.Blob, bm blobMount, self *mskblob.Blob, credentials string) (*mskblob.Blob, error) {
	b := self
	if bm.File != "" {
		rootKey := bm.File
		if isRemote(bm.File) {
			// as it is: its id says which store
		} else if abs, err := filepath.Abs(bm.File); err == nil {
			rootKey = abs
		}
		if b = roots[rootKey]; b == nil {
			var err error
			if b, err = openServedBlob(bm.File, remoteAccess{credentials: credentials}); err != nil {
				return nil, err
			}
			roots[rootKey] = b
		}
	} else if self == nil {
		return nil, fmt.Errorf(`"file" is empty: only a configuration carried inside a blob (serve -auto) may omit it, meaning that same blob`)
	}
	for i, key := range bm.InternalPath {
		child, err := b.OpenBlob(key)
		if err != nil {
			return nil, fmt.Errorf("internal_path[%d]: %w", i, err)
		}
		b = child
	}
	if bm.ID != "" && b.Header().ID != bm.ID {
		return nil, fmt.Errorf("id mismatch (found %s, expected %s)", b.Header().ID, bm.ID)
	}
	return b, nil
}

// mountName is what to call a config entry in a message: its file, plus the keys
// descended through when it mounts a nested blob. An empty file is the blob the
// configuration came out of, selfName.
func mountName(bm blobMount, selfName string) string {
	file := bm.File
	if file == "" {
		file = selfName
	}
	if len(bm.InternalPath) == 0 {
		return fmt.Sprintf("%q", file)
	}
	keys := make([]string, len(bm.InternalPath))
	for i, k := range bm.InternalPath {
		keys[i] = fmt.Sprintf("%q", k)
	}
	return fmt.Sprintf("%q > %s", file, strings.Join(keys, " > "))
}

// parseBlobTemplates parses every template/parse entry of the blob (keyed by its
// URL) so they can be rendered per request.
func parseBlobTemplates(b *mskblob.Blob) (map[string]*template.Template, error) {
	out := map[string]*template.Template{}
	for _, it := range b.Items() {
		// nomux: the handler never routes it, so there is nothing to render it for.
		if it.URL == "" || it.RestType&mskblob.Nomux != 0 || it.RestType&(mskblob.HTMLTemplate|mskblob.Parse) == 0 {
			continue
		}
		data, err := b.Bytes(&it)
		if err != nil {
			return nil, err
		}
		t, err := template.New(it.URL).Parse(string(data))
		if err != nil {
			return nil, fmt.Errorf("parsing template %q: %w", it.URL, err)
		}
		out[it.URL] = t
	}
	return out, nil
}

// mergeVars returns global overlaid with local (local wins).
func mergeVars(global, local map[string]any) map[string]any {
	out := make(map[string]any, len(global)+len(local))
	for k, v := range global {
		out[k] = v
	}
	for k, v := range local {
		out[k] = v
	}
	return out
}

// withHeaders wraps h to add the configured extra headers to every response.
func withHeaders(h http.Handler, headers []headerKV) http.Handler {
	if len(headers) == 0 {
		return h
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, kv := range headers {
			w.Header().Set(kv.Name, kv.Value)
		}
		h.ServeHTTP(w, r)
	})
}

// missingFlag explains a required named flag that wasn't given. Every option is a
// named flag, so order never matters — you can add a forgotten one at the end.
func missingFlag(cmd, want string) error {
	return fmt.Errorf("%s: required flag %s is missing (flags may be given in any order).\n"+
		"(on Windows, a trailing backslash inside quotes — -dir \"C:\\path\\\" — escapes the "+
		"closing quote and merges it with the next argument; drop the trailing backslash.)",
		cmd, want)
}

// parseFlags parses named flags in any order and rejects any leftover positional
// argument (there are none — every option is a flag). The flag package's own
// usage dump is suppressed so only our explanatory errors show.
func parseFlags(fs *flag.FlagSet, args []string) error {
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if rest := fs.Args(); len(rest) > 0 {
		return fmt.Errorf("%s: unexpected argument(s): %q — every option is a named flag (e.g. -blob <file>), so there are no positional arguments", fs.Name(), rest)
	}
	return nil
}

// foldDuplicates returns groups of item URLs that collide when folded to lower
// case — distinct files on a case-sensitive filesystem, but the same entry under
// nocase. Used to warn at manifest time, before a -nocase create would reject them.
func foldDuplicates(items []mskblob.Item) [][]string {
	byFold := map[string][]string{}
	for _, it := range items {
		if it.URL == "" {
			continue
		}
		k := strings.ToLower(it.URL)
		byFold[k] = append(byFold[k], it.URL)
	}
	var groups [][]string
	for _, urls := range byFold {
		if len(urls) > 1 {
			sort.Strings(urls)
			groups = append(groups, urls)
		}
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i][0] < groups[j][0] })
	return groups
}

func usage() {
	fmt.Fprintf(os.Stderr, `Usage: mskblob <command> [flags]

All options are named flags — order never matters; run a command with no flags
to see its own help.

Commands:
  info     -blob <file>                  [-short]
  list     -blob <file>                  [-md | -json] [-o f]
  manifest -dir <dir>                    [-o f] [-base d] [-include g] [-exclude g] [-recurse] [-nocase] [-mime f]
  create   -manifest <f> -out <blob>     [-id guid] [-time t] [-base d] [-nocase] [-skip-unchanged] [-credentials f]
  create   -jobs <file>                  [-force] [-parallel n] [-credentials f]   Pack folders, each into its own blob (see: mskblob create)
  dump     -blob <file> -baseout <dir>   [-manifest f]   (or: -file <key> -out f|-stdout)
  serve    -config <file> | -auto <blob>
  diff     -from <old> -to <new> -out <patch>  [-id guid]
  patch    -from <old> -diff <patch> -out <new>
  upload   -blob <file> -out <s3://id/key>     [-parallel n] [-credentials f]
  version                                Print the version (embed + build info)
  %s

One manifest shape ({id?, nocase?, time?, items:[...]}) is used everywhere; on create the
computed fields (size, crc32, offset) are ignored. list prints a markdown
doc by default (-json for JSON); without -o it goes to stdout, -o f writes a file.

A blob is not updatable in place: to change one, dump it, edit, and create anew.
The guid is automatic unless you pass -id to create. A blob carries a date only
when create is given one (-time, or "time" in the manifest).

info, list, dump and serve also read s3://id/key from an S3-compatible store, and
create and upload write to it. The id is a profile of the JSON file given by
-credentials <file> (or MSKBLOB_CREDENTIALS): it names the store and the bucket.
`, strings.ReplaceAll(MkskillSpec.Usage(false), "\n", "\n  "))
	os.Exit(1)
}
