package main

import (
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"strings"
)

// newCSV writes rows the way mskblob writes its job log: fields parted by
// semicolons, so that a spreadsheet opens them as columns.
func newCSV(w io.Writer) *csv.Writer {
	c := csv.NewWriter(w)
	c.Comma = ';'
	return c
}

func crcText(v uint32) string { return fmt.Sprintf("%08x", v) }

// cmdIndex looks at every route and indexes those whose blob is new or was replaced.
func cmdIndex(g *cluster, st *store, args []string) error {
	force := false
	switch {
	case len(args) == 1 && args[0] == "-force":
		force = true
	case len(args) != 0:
		return fmt.Errorf("index takes the cluster file and, to read again blobs already indexed, -force")
	}
	failed, err := settle(g, st, true, force, func(format string, a ...any) { fmt.Printf(format+"\n", a...) })
	if err != nil {
		return err
	}
	if failed != 0 {
		return fmt.Errorf("%d of %d routes could not be indexed", failed, len(g.Routes))
	}
	return nil
}

// ready indexes the routes that never were, for the commands that only ask.
func ready(g *cluster, st *store) error {
	_, err := settle(g, st, false, false, func(format string, a ...any) { fmt.Fprintf(os.Stderr, format+"\n", a...) })
	return err
}

// cmdInfo tells what the cluster is made of.
func cmdInfo(g *cluster, st *store, args []string) error {
	if len(args) != 0 {
		return fmt.Errorf("info takes the cluster file and nothing else")
	}
	if err := ready(g, st); err != nil {
		return err
	}
	fmt.Printf("cluster %s\nindex %s\n", g.file, g.DB)
	var files, bytes int64
	missing := 0
	for _, name := range g.sorted() {
		r := g.Routes[name]
		b, ok, err := st.blob(name)
		if err != nil {
			return err
		}
		fmt.Println(name)
		for _, loc := range r.Location {
			fmt.Printf("  location         %s\n", loc)
		}
		if r.Source != "" {
			fmt.Printf("  source_original  %s (a folder: compared by report, never served)\n", r.Source)
		}
		if !ok {
			missing++
			fmt.Println("  not indexed: its blob could not be read")
			continue
		}
		nocase := ""
		if b.NoCase {
			nocase = ", nocase"
		}
		fmt.Printf("  blob             id %s, %d files, %s%s, indexed %s\n", b.ID, b.Files, mib(b.Bytes), nocase, b.Indexed)
		files, bytes = files+b.Files, bytes+b.Bytes
	}
	fmt.Printf("%d routes, %d files, %s", len(g.Routes), files, mib(bytes))
	if missing != 0 {
		fmt.Printf(", %d not indexed", missing)
	}
	fmt.Println()
	return nil
}

// listing writes the files a query finds as rows: route;name;size;crc32;sha256.
func listing(st *store, where string, args []any) error {
	w := newCSV(os.Stdout)
	if err := w.Write([]string{"route", "name", "size", "crc32", "sha256"}); err != nil {
		return err
	}
	err := st.entries(where, args, func(e entry) error {
		return w.Write([]string{e.Route, e.Name, fmt.Sprint(e.Size), crcText(e.CRC32), e.SHA256})
	})
	if err != nil {
		return err
	}
	w.Flush()
	return w.Error()
}

// cmdList lists the files of a route, or of them all.
func cmdList(g *cluster, st *store, args []string) error {
	if len(args) > 1 {
		return fmt.Errorf("list takes the cluster file and, to list one route alone, the route")
	}
	if err := ready(g, st); err != nil {
		return err
	}
	if len(args) == 0 {
		return listing(st, "", nil)
	}
	if _, ok := g.Routes[args[0]]; !ok {
		return fmt.Errorf("the cluster has no route %q", args[0])
	}
	return listing(st, "route = ?", []any{args[0]})
}

// cmdFind looks for files by name in every route at once.
func cmdFind(g *cluster, st *store, args []string) error {
	if len(args) != 1 || args[0] == "" {
		return fmt.Errorf("find takes the cluster file and a name, where * stands for any run of characters and ? for one")
	}
	if err := ready(g, st); err != nil {
		return err
	}
	return listing(st, `name LIKE ? ESCAPE '\'`, []any{likePattern(args[0])})
}

// likePattern turns a pattern of * and ? into the one SQLite's LIKE takes, which
// does not tell the case of ASCII letters.
func likePattern(p string) string {
	var b strings.Builder
	for _, r := range p {
		switch r {
		case '*':
			b.WriteByte('%')
		case '?':
			b.WriteByte('_')
		case '%', '_', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// cmdGet writes one file, asked for by its path in the cluster, to a file or to the
// standard output.
func cmdGet(g *cluster, st *store, args []string) error {
	if len(args) < 1 || len(args) > 2 {
		return fmt.Errorf("get takes the cluster file, the path of a file in the cluster and, optionally, where to write it")
	}
	route, name, ok := g.match(args[0])
	if !ok || name == "" {
		return fmt.Errorf("%q is under no route of the cluster", args[0])
	}
	if err := ready(g, st); err != nil {
		return err
	}
	c := newCopies(route, g.Routes[route].Location, g.Credentials, "")
	defer c.Close()
	if _, err := indexFrom(st, c, false); err != nil {
		return fmt.Errorf("%s: %w", route, err)
	}
	b, _, err := st.blob(route)
	if err != nil {
		return err
	}
	e, ok, err := st.entry(route, fold(name, b.NoCase))
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%s has no file %q", route, name)
	}
	out := os.Stdout
	if len(args) == 2 {
		f, err := os.Create(args[1])
		if err != nil {
			return err
		}
		defer f.Close()
		out = f
	}
	if _, err := io.Copy(out, io.NewSectionReader(c, e.Offset, e.Size)); err != nil {
		return err
	}
	if out != os.Stdout {
		return out.Close()
	}
	return nil
}
