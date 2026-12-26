package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pablo-botella/mskblob"
)

// jobsFile is what `create -jobs` reads: folders to pack, each into its own blob.
type jobsFile struct {
	// Credentials is the file with the profiles the s3:// outputs name. A relative
	// path is taken from the folder of the jobs file. -credentials overrides it.
	Credentials string `json:"credentials"`
	// NoCase makes every blob case-insensitive: its files are found whatever the
	// case they are asked in. Two names of a folder that differ only in case then
	// fail its job.
	NoCase bool `json:"nocase"`
	// Recurse packs the folders inside each folder too: a file is then named by
	// its path from the job's folder, with forward slashes.
	Recurse bool `json:"recurse"`
	// Log is a file that gets a line per job as it ends, to count with afterwards.
	// A relative path is taken from the folder of the jobs file.
	Log string `json:"log"`
	// Parallel is how many parts of a blob go to the store at once; 0 leaves it to
	// -parallel, which overrides it, and to its default.
	Parallel int `json:"parallel"`
	// Resume is a file that keeps the uploads begun and not finished, so that the
	// next run goes on with them: a blob that was cut is not sent again from the
	// start. A relative path is taken from the folder of the jobs file.
	Resume string `json:"resume"`
	Jobs   []job  `json:"jobs"`
}

// job packs every file of Folder, under its name, into the blob Out.
type job struct {
	Folder string `json:"folder"`
	Out    string `json:"out"`
}

// runJobs does the jobs of a file one after another. One that fails does not stop
// the rest: they are all tried, and the ones that failed are told at the end.
// Interrupting it gives up the one under way and does not start the others.
func runJobs(file string, a remoteAccess, force bool) error {
	raw, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("create: cannot read the jobs file: %w", err)
	}
	var jf jobsFile
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields() // a misspelt field would otherwise be a job half said
	if err := dec.Decode(&jf); err != nil {
		return fmt.Errorf("create: jobs file %q: %w", file, err)
	}
	if len(jf.Jobs) == 0 {
		return fmt.Errorf("create: jobs file %q has no jobs", file)
	}
	if a.credentials == "" && jf.Credentials != "" {
		a.credentials = jf.Credentials
		if !filepath.IsAbs(a.credentials) {
			a.credentials = filepath.Join(filepath.Dir(file), a.credentials)
		}
	}
	if a.parallel == 0 {
		a.parallel = jf.Parallel
	}
	if _, err := a.sending(); err != nil {
		return fmt.Errorf("create: jobs file %q: %s", file, strings.NewReplacer("-parallel", "\"parallel\"").Replace(err.Error()))
	}
	// Everything that can be told before reading a single file is told now, for all
	// of them: a mistake in the last job should not wait for the others to finish.
	outs := map[string]int{}
	for i, j := range jf.Jobs {
		n := i + 1
		if j.Folder == "" || j.Out == "" {
			return fmt.Errorf("create: jobs file %q: job %d needs both \"folder\" and \"out\"", file, n)
		}
		if fi, err := os.Stat(j.Folder); err != nil {
			return fmt.Errorf("create: jobs file %q: job %d: %w", file, n, err)
		} else if !fi.IsDir() {
			return fmt.Errorf("create: jobs file %q: job %d: %q is not a folder", file, n, j.Folder)
		}
		if first, dup := outs[j.Out]; dup {
			return fmt.Errorf("create: jobs file %q: jobs %d and %d write the same blob %q", file, first, n, j.Out)
		}
		outs[j.Out] = n
		if isRemote(j.Out) {
			if _, _, _, err := locate(j.Out, a); err != nil {
				return fmt.Errorf("create: jobs file %q: job %d: %w", file, n, err)
			}
		}
	}

	if jf.Resume != "" {
		name := jf.Resume
		if !filepath.IsAbs(name) {
			name = filepath.Join(filepath.Dir(file), name)
		}
		if a.resume, err = openResume(name); err != nil {
			return fmt.Errorf("create: jobs file %q: the resume file: %w", file, err)
		}
	}

	var log *jobLog
	if jf.Log != "" {
		name := jf.Log
		if !filepath.IsAbs(name) {
			name = filepath.Join(filepath.Dir(file), name)
		}
		if log, err = openJobLog(name); err != nil {
			return fmt.Errorf("create: jobs file %q: the log: %w", file, err)
		}
		defer log.close()
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	var failed []string
	var files, bytes int64
	skipped := 0
	for i, j := range jf.Jobs {
		r := jobResult{job: j, status: "not started", began: time.Now()}
		if ctx.Err() != nil {
			r.ended, r.err = r.began, errors.New("interrupted before it began")
		} else if h, made := alreadyMade(j, a); made && !force {
			// A run before this one made it, and it is still there.
			r.header, r.ended, r.status = h, r.began, "skipped"
			skipped++
			fmt.Printf("job %d of %d: %s is already made (%d files, id %s): skipped\n", i+1, len(jf.Jobs), j.Out, h.Count, h.ID)
			if log != nil {
				if err := log.add(r); err != nil {
					fmt.Fprintf(os.Stderr, "warning: the log could not be written: %v\n", err)
					log = nil
				}
			}
			continue
		} else {
			r.header, r.parts, r.err = runJob(ctx, j, a, jf.Recurse, mskblob.Options{NoCase: jf.NoCase})
			r.ended, r.status = time.Now(), "failed"
		}
		if r.err == nil {
			r.status = "ok"
			files, bytes = files+int64(r.header.Count), bytes+r.header.DataSize
			r.print(i+1, len(jf.Jobs))
			if a.resume != nil {
				if err := a.resume.finished(j.Out, r.header.ID); err != nil {
					fmt.Fprintf(os.Stderr, "warning: %s is made, but %q could not be told: the next run will make it again: %v\n", j.Out, a.resume.path, err)
				}
			}
		} else {
			fmt.Fprintf(os.Stderr, "job %d of %d failed: %s: %v\n", i+1, len(jf.Jobs), j.Out, r.err)
			failed = append(failed, fmt.Sprintf("%s: %v", j.Out, r.err))
		}
		if log != nil {
			if err := log.add(r); err != nil {
				fmt.Fprintf(os.Stderr, "warning: the log could not be written: %v\n", err)
				log = nil // said once
			}
		}
	}
	elapsed := time.Since(started)
	already := ""
	if skipped > 0 {
		already = fmt.Sprintf(", %d already made", skipped)
	}
	fmt.Printf("%d jobs: %d done%s, %d failed — %d files, %s in %s (%s)\n", len(jf.Jobs), len(jf.Jobs)-len(failed)-skipped, already, len(failed),
		files, sizeText(bytes), took(started), speedText(bytes, elapsed))
	if len(failed) > 0 {
		return fmt.Errorf("create: %d of %d jobs did not make their blob:\n  %s", len(failed), len(jf.Jobs), strings.Join(failed, "\n  "))
	}
	return nil
}

// jobResult is how a job went: what is printed, and a line of the log.
type jobResult struct {
	job
	status       string // ok, skipped, failed, not started
	header       mskblob.Header
	parts        int // pieces it went to the store in; 0 for a file
	began, ended time.Time
	err          error
}

const jobTime = "2006-01-02 15:04:05"

func (r jobResult) print(n, of int) {
	fmt.Printf("job %d of %d: %s\n", n, of, r.Out)
	fmt.Printf("  folder:   %s\n", r.Folder)
	fmt.Printf("  files:    %d\n", r.header.Count)
	fmt.Printf("  bytes:    %d (%s)\n", r.header.DataSize, sizeText(r.header.DataSize))
	fmt.Printf("  started:  %s\n", r.began.Format(jobTime))
	fmt.Printf("  finished: %s\n", r.ended.Format(jobTime))
	fmt.Printf("  elapsed:  %s\n", r.ended.Sub(r.began).Round(time.Second))
	fmt.Printf("  speed:    %s\n", speedText(r.header.DataSize, r.ended.Sub(r.began)))
	if r.parts > 0 {
		fmt.Printf("  parts:    %d\n", r.parts)
	}
	fmt.Printf("  id:       %s\n", r.header.ID)
}

// sizeText is a number of bytes for a person to read.
func sizeText(n int64) string {
	const mib, gib = 1 << 20, 1 << 30
	if n >= gib {
		return fmt.Sprintf("%.2f GiB", float64(n)/gib)
	}
	return fmt.Sprintf("%.2f MiB", float64(n)/mib)
}

// mibPerSecond is the pace of n bytes in d; 0 when d is too short to tell.
func mibPerSecond(n int64, d time.Duration) float64 {
	if d < time.Millisecond {
		return 0
	}
	return float64(n) / (1 << 20) / d.Seconds()
}

func speedText(n int64, d time.Duration) string {
	return fmt.Sprintf("%.2f MiB/s", mibPerSecond(n, d))
}

// jobLog is the file `"log"` names: a line per job, as it ends, for whoever wants
// to count afterwards. It is added to, never started again, so the runs of a jobs
// file pile up in it; the header line is written when the file is new.
type jobLog struct {
	f *os.File
	w *csv.Writer
}

var jobLogHeader = []string{"out", "folder", "status", "files", "bytes", "started", "finished", "seconds", "mib_per_s", "parts", "id", "error"}

func openJobLog(name string) (*jobLog, error) {
	f, err := os.OpenFile(name, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	l := &jobLog{f: f, w: csv.NewWriter(f)}
	l.w.Comma = ';'
	if fi, err := f.Stat(); err == nil && fi.Size() == 0 {
		if err := l.line(jobLogHeader); err != nil {
			f.Close()
			return nil, err
		}
	}
	return l, nil
}

// line writes one record and leaves it on disk: a run that is cut keeps the jobs
// that ended.
func (l *jobLog) line(fields []string) error {
	if err := l.w.Write(fields); err != nil {
		return err
	}
	l.w.Flush()
	if err := l.w.Error(); err != nil {
		return err
	}
	return l.f.Sync()
}

func (l *jobLog) add(r jobResult) error {
	const stamp = "2006-01-02T15:04:05"
	d := r.ended.Sub(r.began)
	fields := []string{r.Out, r.Folder, r.status, "", "", r.began.Format(stamp), r.ended.Format(stamp),
		strconv.FormatInt(int64(d.Round(time.Second)/time.Second), 10), "", "", "", ""}
	if r.err == nil {
		fields[3] = strconv.FormatUint(uint64(r.header.Count), 10)
		fields[4] = strconv.FormatInt(r.header.DataSize, 10)
		fields[8] = strconv.FormatFloat(mibPerSecond(r.header.DataSize, d), 'f', 2, 64)
		fields[9] = strconv.Itoa(r.parts)
		fields[10] = r.header.ID
	} else {
		fields[11] = strings.Join(strings.Fields(r.err.Error()), " ") // on one line
	}
	return l.line(fields)
}

func (l *jobLog) close() { l.f.Close() }

// alreadyMade tells whether a run before this one made the blob of a job and it is
// still there: the resume file says it was finished, and what is found under that
// name is a blob with the id it was given then. One that was removed, replaced or
// cannot be read is made again.
func alreadyMade(j job, a remoteAccess) (mskblob.Header, bool) {
	if a.resume == nil {
		return mskblob.Header{}, false
	}
	id := a.resume.madeID(j.Out)
	if id == "" {
		return mskblob.Header{}, false
	}
	h, err := readHeader(j.Out, a)
	return h, err == nil && h.ID == id
}

// runJob packs the files of one folder into its blob. The folder is only read.
func runJob(ctx context.Context, j job, a remoteAccess, recurse bool, opts mskblob.Options) (h mskblob.Header, parts int, err error) {
	m := mskblob.NewManifest("")
	n, err := m.AddFolder(j.Folder, mskblob.FolderOptions{Recurse: recurse})
	if err != nil {
		return h, 0, fmt.Errorf("scanning %q: %w", j.Folder, err)
	}
	if n == 0 {
		return h, 0, fmt.Errorf("folder %q has no files", j.Folder)
	}
	for i := range m.Items { // AddFolder leaves them relative to the folder
		m.Items[i].Src = filepath.Join(j.Folder, filepath.FromSlash(m.Items[i].Src))
	}
	// Without "recurse" the folders inside it are not packed: say so, they may be
	// expected to be.
	if entries, err := os.ReadDir(j.Folder); err == nil && !recurse {
		inside := 0
		for _, e := range entries {
			if e.IsDir() {
				inside++
			}
		}
		if inside > 0 {
			fmt.Fprintf(os.Stderr, "warning: %q has %d folders inside it, which are not packed: only its own files are (\"recurse\": true packs them)\n", j.Folder, inside)
		}
	}
	if isRemote(j.Out) {
		return storeBlob(ctx, j.Out, a, m.Items, opts, nil)
	}
	if _, err := mskblob.Write(j.Out, m.Items, opts); err != nil {
		return h, 0, err
	}
	h, err = mskblob.ReadHeader(j.Out)
	return h, 0, err
}
