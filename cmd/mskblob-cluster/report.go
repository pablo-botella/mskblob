package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pablo-botella/mskblob"
)

// What report reads at once when nothing is said, the most that can be asked for,
// and the size of what is asked of a blob in one go.
const (
	defaultParallel = 16
	maxParallel     = 32
	pieceSize       = 4 << 20
)

// What the check of a file of a blob came to.
const (
	checkedOK     = "ok"
	checkedBadCRC = "crc32 differs"
	checkedUnread = "not read"
)

// cmdReport writes what the cluster holds, file by file, and how it compares.
//
// On its own it lists what the indexes of the blobs say, which reads no data. With
// -sha256 every blob is read whole: each file gets its SHA-256 and its CRC-32 is
// worked out again and compared with the one the blob carries, which is what shows
// that the bytes kept are the ones that were packed. With -source the folders the
// blobs were made from are read too and the two sides compared.
func cmdReport(g *cluster, st *store, args []string) error {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	out := fs.String("out", "", "beginning of the names of the files written: <out>_summary.csv, <out>_blobs.csv, ...")
	hash := fs.Bool("sha256", false, "read the blobs whole: SHA-256 of every file, and its CRC-32 checked")
	source := fs.Bool("source", false, `read the folders of "source_original" too, and compare them with the blobs`)
	parallel := fs.Int("parallel", defaultParallel, fmt.Sprintf("how much is read at once, 1 to %d", maxParallel))
	if err := fs.Parse(args); err != nil {
		return err
	}
	switch {
	case fs.NArg() != 0:
		return fmt.Errorf("report: %q is not something it takes", fs.Arg(0))
	case *out == "":
		return errors.New("report: -out <name> is needed: the files are written as <name>_summary.csv, <name>_blobs.csv, ...")
	case *parallel < 1 || *parallel > maxParallel:
		return fmt.Errorf("report: -parallel is %d: it goes from 1 to %d", *parallel, maxParallel)
	}
	say := func(format string, a ...any) { fmt.Fprintf(os.Stderr, format+"\n", a...) }

	problems, err := settle(g, st, true, false, say)
	if err != nil {
		return err
	}
	if *hash {
		for _, name := range g.sorted() {
			if _, ok, err := st.blob(name); err != nil {
				return err
			} else if !ok {
				continue // already told, and counted
			}
			if err := hashRoute(g, st, name, *parallel, say); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
	}
	if *source {
		if _, err := st.db.Exec("DELETE FROM folders; DELETE FROM sources;"); err != nil {
			return err
		}
		none := true
		for _, name := range g.sorted() {
			if g.Routes[name].Source == "" {
				continue
			}
			none = false
			if err := scanRoute(g, st, name, *hash, *parallel, say); err != nil {
				problems++
				say("%s: %v", name, err)
			}
		}
		if none {
			return errors.New(`report: -source compares the blobs with the folders they were made from, and no route of the cluster has a "source_original"`)
		}
	}

	n, err := writeSummary(g, st, *out+"_summary.csv", *source)
	if err != nil {
		return err
	}
	problems += n
	if err := writeBlobs(st, *out+"_blobs.csv"); err != nil {
		return err
	}
	written := []string{*out + "_summary.csv", *out + "_blobs.csv"}
	if *source {
		if err := writeSources(st, *out+"_sources.csv"); err != nil {
			return err
		}
		n, err := writeDiff(st, *out+"_diff.csv")
		if err != nil {
			return err
		}
		problems += n
		written = append(written, *out+"_sources.csv", *out+"_diff.csv")
	}
	for _, f := range written {
		fmt.Println("written", f)
	}
	if problems != 0 {
		return fmt.Errorf("report: %d problems: see %s_summary.csv", problems, *out)
	}
	what := "the indexes of the blobs were listed; no data was read"
	switch {
	case *hash && *source:
		what = "every blob was read whole and matches its index and its folder"
	case *hash:
		what = "every blob was read whole and matches its index"
	case *source:
		what = "the indexes of the blobs match their folders; the data of the blobs was not read"
	}
	fmt.Println("report: nothing wrong:", what)
	return nil
}

// progress tells on a terminal how a long read goes.
type progress struct {
	done  atomic.Int64
	total int64
	stop  chan struct{}
	wg    sync.WaitGroup
	began time.Time
}

func startProgress(what string, total int64) *progress {
	p := &progress{total: total, stop: make(chan struct{}), began: time.Now()}
	if st, err := os.Stderr.Stat(); err != nil || st.Mode()&os.ModeCharDevice == 0 || total == 0 {
		return p
	}
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-p.stop:
				fmt.Fprintf(os.Stderr, "\r%72s\r", "")
				return
			case <-t.C:
				d := p.done.Load()
				fmt.Fprintf(os.Stderr, "\r%-72s", fmt.Sprintf("%s: %d of %d MiB (%d%%), %s",
					what, d>>20, p.total>>20, d*100/p.total, p.pace()))
			}
		}
	}()
	return p
}

func (p *progress) pace() string {
	s := time.Since(p.began).Seconds()
	if s <= 0 {
		return "0.00 MiB/s"
	}
	return fmt.Sprintf("%.2f MiB/s", float64(p.done.Load())/(1<<20)/s)
}

func (p *progress) end() {
	close(p.stop)
	p.wg.Wait()
}

// counting passes on what is read through it to a progress.
type counting struct {
	r io.Reader
	p *progress
}

func (c counting) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	c.p.done.Add(int64(n))
	return n, err
}

// hashRoute reads the blob of a route from its first file to its last and leaves in
// the index the SHA-256 of each and whether its CRC-32 is the one the blob says.
// It reads them all every time: what it says is about the bytes there now.
func hashRoute(g *cluster, st *store, name string, parallel int, say func(string, ...any)) error {
	b, _, err := st.blob(name)
	if err != nil {
		return err
	}
	var todo []entry
	err = st.entries("route = ?", []any{name}, func(e entry) error {
		todo = append(todo, e)
		return nil
	})
	if err != nil {
		return err
	}
	if len(todo) == 0 {
		return nil
	}
	c := newCopies(name, g.Routes[name].Location, g.Credentials, b.ID)
	defer c.Close()

	from, to := todo[0].Offset, todo[0].Offset
	for _, e := range todo {
		to = max(to, e.Offset+e.Size)
	}
	pr := startProgress(name, to-from)
	in := readAhead(c, from, to, pieceSize, parallel)
	defer in.Close()
	stream := counting{in, pr}

	tx, err := st.db.Begin()
	if err != nil {
		pr.end()
		return err
	}
	defer tx.Rollback()
	upd, err := tx.Prepare("UPDATE entries SET sha256 = ?, checked = ? WHERE route = ? AND fold = ?")
	if err != nil {
		pr.end()
		return err
	}
	defer upd.Close()

	pos, bad := from, 0
	var broken error
	buf := make([]byte, 256<<10)
	for _, e := range todo { // in the order they are in the blob
		sum, state := "", checkedUnread
		if broken == nil && e.Offset >= pos {
			if _, err := io.CopyN(io.Discard, stream, e.Offset-pos); err != nil {
				broken = err
			} else {
				crc, sha := crc32.NewIEEE(), sha256.New()
				n, err := io.CopyBuffer(io.MultiWriter(crc, sha), io.LimitReader(stream, e.Size), buf)
				pos = e.Offset + n
				switch {
				case err != nil:
					broken = err
				case n != e.Size:
					broken = io.ErrUnexpectedEOF
				case crc.Sum32() != e.CRC32:
					state = checkedBadCRC
					sum = hex.EncodeToString(sha.Sum(nil))
				default:
					state = checkedOK
					sum = hex.EncodeToString(sha.Sum(nil))
				}
			}
		}
		if state != checkedOK {
			bad++
		}
		if _, err := upd.Exec(sum, state, name, e.Fold); err != nil {
			pr.end()
			return err
		}
	}
	pr.end()
	if err := tx.Commit(); err != nil {
		return err
	}
	switch {
	case broken != nil:
		say("%s: the blob could not be read whole: %v", name, broken)
	case bad != 0:
		say("%s: %d files read, %s, %s: %d do not match their CRC-32", name, len(todo), mib(to-from), pr.pace(), bad)
	default:
		say("%s: %d files read, %s, %s: all match their CRC-32", name, len(todo), mib(to-from), pr.pace())
	}
	return nil
}

// scanRoute reads the folder a blob was made from: the name, size and CRC-32 of
// every file, and its SHA-256 when asked.
func scanRoute(g *cluster, st *store, name string, hash bool, parallel int, say func(string, ...any)) error {
	folder := g.Routes[name].Source
	if fi, err := os.Stat(folder); err != nil {
		return fmt.Errorf(`"source_original": %w`, err)
	} else if !fi.IsDir() {
		return fmt.Errorf(`"source_original" %q is not a folder`, folder)
	}
	// Listed the way a blob made out of the folder names its files.
	m := mskblob.NewManifest("")
	if _, err := m.AddFolder(folder, mskblob.FolderOptions{Recurse: g.Recurse}); err != nil {
		return fmt.Errorf(`"source_original": %w`, err)
	}
	b, _, err := st.blob(name)
	if err != nil {
		return err
	}

	type result struct {
		name, sum, err string
		size           int64
		crc            uint32
	}
	var total int64
	for _, it := range m.Items {
		if fi, err := os.Stat(filepath.Join(folder, filepath.FromSlash(it.Src))); err == nil {
			total += fi.Size()
		}
	}
	pr := startProgress(name+" folder", total)
	jobs := make(chan mskblob.Item)
	results := make(chan result)
	var wg sync.WaitGroup
	for range parallel {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 256<<10)
			for it := range jobs {
				r := result{name: it.URL}
				f, err := os.Open(filepath.Join(folder, filepath.FromSlash(it.Src)))
				if err == nil {
					crc, sha := crc32.NewIEEE(), sha256.New()
					var w io.Writer = crc
					if hash {
						w = io.MultiWriter(crc, sha)
					}
					r.size, err = io.CopyBuffer(w, counting{f, pr}, buf)
					f.Close()
					r.crc = crc.Sum32()
					if hash && err == nil {
						r.sum = hex.EncodeToString(sha.Sum(nil))
					}
				}
				if err != nil {
					r.err = err.Error()
				}
				results <- r
			}
		}()
	}
	go func() {
		for _, it := range m.Items {
			jobs <- it
		}
		close(jobs)
		wg.Wait()
		close(results)
	}()

	fail := func(err error) error {
		for range results { // lets the readers end
		}
		pr.end()
		return err
	}
	tx, err := st.db.Begin()
	if err != nil {
		return fail(err)
	}
	defer tx.Rollback()
	ins, err := tx.Prepare("INSERT OR REPLACE INTO sources (route, fold, name, size, crc32, sha256, error) VALUES (?, ?, ?, ?, ?, ?, ?)")
	if err != nil {
		return fail(err)
	}
	defer ins.Close()
	unread := 0
	for r := range results {
		if r.err != "" {
			unread++
		}
		if _, err := ins.Exec(name, fold(r.name, b.NoCase), r.name, r.size, int64(r.crc), r.sum, r.err); err != nil {
			return fail(err)
		}
	}
	pr.end()
	if _, err := tx.Exec("INSERT INTO folders (route, folder, scanned) VALUES (?, ?, ?)", name, folder, now()); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if unread != 0 {
		say("%s: folder %s: %d files, %d of them could not be read", name, folder, len(m.Items), unread)
	} else {
		say("%s: folder %s: %d files read, %s, %s", name, folder, len(m.Items), mib(total), pr.pace())
	}
	return nil
}

// csvFile writes a file of rows; done closes it, and says what went wrong.
func csvFile(path string, header ...string) (write func(...string), done func() error, err error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, nil, err
	}
	w := newCSV(f)
	w.Write(header)
	return func(row ...string) { w.Write(row) }, func() error {
		w.Flush()
		if err := w.Error(); err != nil {
			f.Close()
			return err
		}
		return f.Close()
	}, nil
}

// writeSummary writes a row for the blob of every route and one for its folder when
// it was read, each saying what it is: a blob is one thing and a folder another.
// It returns how many files are wrong on their own: not read, or not their CRC-32.
func writeSummary(g *cluster, st *store, path string, source bool) (problems int, err error) {
	write, done, err := csvFile(path, "route", "kind", "origin", "id", "files", "bytes", "sha256", "wrong")
	if err != nil {
		return 0, err
	}
	for _, name := range g.sorted() {
		b, ok, err := st.blob(name)
		if err != nil {
			return 0, err
		}
		if !ok {
			write(name, "blob", g.Routes[name].Location[0], "", "", "", "", "not read")
			continue
		}
		var hashed, wrong int
		if err := st.db.QueryRow("SELECT COALESCE(SUM(sha256 <> ''), 0), COALESCE(SUM(checked NOT IN ('', ?)), 0) FROM entries WHERE route = ?",
			checkedOK, name).Scan(&hashed, &wrong); err != nil {
			return 0, err
		}
		problems += wrong
		write(name, "blob", b.Location, b.ID, fmt.Sprint(b.Files), fmt.Sprint(b.Bytes), fmt.Sprint(hashed), fmt.Sprint(wrong))
		if !source {
			continue
		}
		var folder string
		switch err := st.db.QueryRow("SELECT folder FROM folders WHERE route = ?", name).Scan(&folder); {
		case errors.Is(err, sql.ErrNoRows):
			if src := g.Routes[name].Source; src != "" {
				write(name, "folder", src, "", "", "", "", "not read")
			}
			continue
		case err != nil:
			return 0, err
		}
		var files, bytes int64
		if err := st.db.QueryRow("SELECT COUNT(*), COALESCE(SUM(size), 0), COALESCE(SUM(sha256 <> ''), 0), COALESCE(SUM(error <> ''), 0) FROM sources WHERE route = ?",
			name).Scan(&files, &bytes, &hashed, &wrong); err != nil {
			return 0, err
		}
		problems += wrong
		write(name, "folder", folder, "", fmt.Sprint(files), fmt.Sprint(bytes), fmt.Sprint(hashed), fmt.Sprint(wrong))
	}
	return problems, done()
}

// writeBlobs writes every file of every blob.
func writeBlobs(st *store, path string) error {
	write, done, err := csvFile(path, "route", "name", "size", "crc32", "sha256", "checked")
	if err != nil {
		return err
	}
	err = st.entries("", nil, func(e entry) error {
		write(e.Route, e.Name, fmt.Sprint(e.Size), crcText(e.CRC32), e.SHA256, e.Checked)
		return nil
	})
	if err != nil {
		done()
		return err
	}
	return done()
}

// writeSources writes every file of every folder read.
func writeSources(st *store, path string) error {
	write, done, err := csvFile(path, "route", "name", "size", "crc32", "sha256", "error")
	if err != nil {
		return err
	}
	rows, err := st.db.Query("SELECT route, name, size, crc32, sha256, error FROM sources ORDER BY route, fold")
	if err != nil {
		done()
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var route, name, sum, bad string
		var size, crc int64
		if err := rows.Scan(&route, &name, &size, &crc, &sum, &bad); err != nil {
			done()
			return err
		}
		write(route, name, fmt.Sprint(size), crcText(uint32(crc)), sum, bad)
	}
	if err := rows.Err(); err != nil {
		done()
		return err
	}
	return done()
}

// writeDiff writes a row for every file that is not the same in a blob and in the
// folder it was made from, and returns how many there are. Only the routes whose
// folder was read are compared.
func writeDiff(st *store, path string) (int, error) {
	write, done, err := csvFile(path, "route", "name", "status", "blob_size", "source_size", "blob_crc32", "source_crc32", "blob_sha256", "source_sha256")
	if err != nil {
		return 0, err
	}
	rows, err := st.db.Query(`
		SELECT COALESCE(e.route, s.route), COALESCE(e.name, s.name),
		       e.size, s.size, e.crc32, s.crc32, e.sha256, s.sha256, s.error
		FROM (SELECT * FROM entries WHERE route IN (SELECT route FROM folders)) e
		FULL OUTER JOIN sources s ON s.route = e.route AND s.fold = e.fold
		WHERE e.fold IS NULL OR s.fold IS NULL OR s.error <> '' OR e.size <> s.size OR e.crc32 <> s.crc32
		   OR (e.sha256 <> '' AND s.sha256 <> '' AND e.sha256 <> s.sha256)
		ORDER BY 1, 2`)
	if err != nil {
		done()
		return 0, err
	}
	defer rows.Close()
	n := 0
	num := func(v sql.NullInt64) string {
		if !v.Valid {
			return ""
		}
		return fmt.Sprint(v.Int64)
	}
	crc := func(v sql.NullInt64) string {
		if !v.Valid {
			return ""
		}
		return crcText(uint32(v.Int64))
	}
	for rows.Next() {
		var route, name string
		var bs, ss, bc, sc sql.NullInt64
		var bh, sh, serr sql.NullString
		if err := rows.Scan(&route, &name, &bs, &ss, &bc, &sc, &bh, &sh, &serr); err != nil {
			done()
			return 0, err
		}
		status := "sha256 differs"
		switch {
		case !bs.Valid:
			status = "missing in blob"
		case !ss.Valid:
			status = "missing in source"
		case serr.String != "":
			status = "source not read"
		case bs.Int64 != ss.Int64:
			status = "size differs"
		case bc.Int64 != sc.Int64:
			status = "crc32 differs"
		}
		write(route, name, status, num(bs), num(ss), crc(bc), crc(sc), bh.String, sh.String)
		n++
	}
	if err := rows.Err(); err != nil {
		done()
		return 0, err
	}
	return n, done()
}
