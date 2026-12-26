package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pablo-botella/mskblob"
)

// writeJobs writes a jobs file next to nothing else and returns its path.
func writeJobs(t *testing.T, jf any) string {
	t.Helper()
	raw, err := json.Marshal(jf)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "jobs.json")
	if err := os.WriteFile(file, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return file
}

// folderOf makes a folder with the given files, and one inside it that is not packed.
func folderOf(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// create -jobs packs each folder into its blob, in a store or on disk, reads the
// folders and nothing else, and goes on when a job fails.
func TestCreateJobs(t *testing.T) {
	s, _, credentials := remoteSetup(t, "AKEY", "x")
	first := folderOf(t, map[string]string{"a.txt": "first a", "B.PDF": "first b"})
	second := folderOf(t, map[string]string{"c.txt": "second c"})
	os.Mkdir(filepath.Join(second, "inside"), 0o755)
	os.WriteFile(filepath.Join(second, "inside", "d.txt"), []byte("not packed"), 0o644)
	empty := t.TempDir()
	local := filepath.Join(t.TempDir(), "second.blob")

	logFile := filepath.Join(t.TempDir(), "jobs.csv")
	file := writeJobs(t, jobsFile{Credentials: credentials, NoCase: true, Log: logFile, Jobs: []job{
		{Folder: first, Out: "s3://web/months/first.blob"},
		{Folder: empty, Out: "s3://web/months/empty.blob"},
		{Folder: second, Out: local},
	}})
	var err error
	var warned string
	out := captured(t, &os.Stdout, func() {
		warned = captured(t, &os.Stderr, func() { err = cmdCreate([]string{"-jobs", file}) })
	})
	if err == nil || !strings.Contains(err.Error(), "1 of 3 jobs") || !strings.Contains(err.Error(), "empty.blob") {
		t.Errorf("err = %v, want the job of the empty folder told", err)
	}
	if !strings.Contains(out, "first.blob") || !strings.Contains(out, "files:    2") || !strings.Contains(out, "job 3 of 3") ||
		!strings.Contains(out, "bytes:    14 (") || !strings.Contains(out, "parts:    1") || !strings.Contains(out, "elapsed:") ||
		!strings.Contains(out, "3 jobs: 2 done, 1 failed — 3 files") {
		t.Errorf("output %q", out)
	}
	if !strings.Contains(warned, "1 folders inside it") {
		t.Errorf("no word of the folder that was not packed: %q", warned)
	}
	if _, ok := s.objects["/bucket/months/empty.blob"]; ok {
		t.Error("the job that failed left a blob in the store")
	}

	// The log has a line per job, the one that failed too, and is added to.
	lines := strings.Split(strings.TrimSpace(string(mustRead(t, logFile))), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "out;folder;status;files;bytes;started;finished;seconds;mib_per_s;parts;id;error") {
		t.Fatalf("the log is %q", lines)
	}
	for i, want := range []string{"s3://web/months/first.blob;" + first + ";ok;2;14;", "s3://web/months/empty.blob;" + empty + ";failed;;;", local + ";" + second + ";ok;1;8;"} {
		if !strings.HasPrefix(lines[i+1], want) {
			t.Errorf("line %d of the log is %q, want it to begin %q", i+1, lines[i+1], want)
		}
	}
	if !strings.Contains(lines[2], "has no files") || len(strings.Split(lines[1], ";")) != 12 {
		t.Errorf("the log says %q and %q", lines[1], lines[2])
	}
	captured(t, &os.Stdout, func() { captured(t, &os.Stderr, func() { cmdCreate([]string{"-jobs", file}) }) })
	if again := strings.Split(strings.TrimSpace(string(mustRead(t, logFile))), "\n"); len(again) != 7 {
		t.Errorf("run again, the log has %d lines, want the 4 it had and 3 more", len(again))
	}

	// The blob in the store reads back with the files of its folder, by name.
	list := captured(t, &os.Stdout, func() {
		if err := cmdListing([]string{"-blob", "s3://web/months/first.blob", "-credentials", credentials}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(list, "a.txt") || !strings.Contains(list, "B.PDF") {
		t.Errorf("listing %q", list)
	}
	got := captured(t, &os.Stdout, func() {
		if err := cmdDump([]string{"-blob", "s3://web/months/first.blob", "-credentials", credentials, "-file", "/b.pdf", "-stdout"}); err != nil {
			t.Fatal(err)
		}
	})
	if got != "first b" {
		t.Errorf("B.PDF reads %q", got)
	}
	b, err := mskblob.Open(local)
	if err != nil {
		t.Fatal(err)
	}
	if !b.Header().NoCase {
		t.Error("the blob on disk does not fold case, and the jobs file says nocase")
	}
	if n := len(b.Items()); n != 1 {
		t.Errorf("the blob on disk has %d entries, want the one file of its folder", n)
	}
	b.Close()

	// The folders are as they were.
	for name, text := range map[string]string{filepath.Join(first, "a.txt"): "first a", filepath.Join(first, "B.PDF"): "first b", filepath.Join(second, "inside", "d.txt"): "not packed"} {
		if string(mustRead(t, name)) != text {
			t.Errorf("%s was touched", name)
		}
	}
	if left, _ := os.ReadDir(first); len(left) != 2 {
		t.Errorf("the folder has %d entries after being packed, want its 2 files", len(left))
	}
}

// What is wrong in a jobs file is told before any job is done.
func TestCreateJobsRefused(t *testing.T) {
	s, _, credentials := remoteSetup(t, "AKEY", "x")
	folder := folderOf(t, map[string]string{"a.txt": "a"})
	notFolder := filepath.Join(folder, "a.txt")
	good := job{Folder: folder, Out: "s3://web/good.blob"}
	for _, c := range []struct {
		name string
		jf   any
		want string
	}{
		{"no jobs", jobsFile{Credentials: credentials}, "no jobs"},
		{"no out", jobsFile{Credentials: credentials, Jobs: []job{good, {Folder: folder}}}, "job 2 needs both"},
		{"no folder there", jobsFile{Credentials: credentials, Jobs: []job{good, {Folder: filepath.Join(folder, "none"), Out: "x.blob"}}}, "job 2"},
		{"a file for a folder", jobsFile{Credentials: credentials, Jobs: []job{good, {Folder: notFolder, Out: "x.blob"}}}, "is not a folder"},
		{"the same blob twice", jobsFile{Credentials: credentials, Jobs: []job{good, good}}, "jobs 1 and 2 write the same blob"},
		{"an unknown profile", jobsFile{Credentials: credentials, Jobs: []job{good, {Folder: folder, Out: "s3://nobody/x.blob"}}}, `no profile "nobody"`},
		{"no credentials", jobsFile{Jobs: []job{good}}, "-credentials"},
		{"too many parts at once", jobsFile{Credentials: credentials, Parallel: 33, Jobs: []job{good}}, `"parallel" is 33`},
		{"a misspelt field", map[string]any{"jobs": []map[string]string{{"folder": folder, "out": "x.blob", "recurse": "yes"}}}, "unknown field"},
	} {
		err := cmdCreate([]string{"-jobs", writeJobs(t, c.jf)})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
		if _, ok := s.objects["/bucket/good.blob"]; ok {
			t.Fatalf("%s: a job was done before the file was found wrong", c.name)
		}
	}
	if err := cmdCreate([]string{"-jobs", "j.json", "-out", "x.blob"}); err == nil || !strings.Contains(err.Error(), "without -manifest and -out") {
		t.Errorf("-jobs with -out: %v", err)
	}
	if err := cmdCreate([]string{"-jobs", "j.json", "-parallel", "-2"}); err == nil || !strings.Contains(err.Error(), "-parallel is -2") {
		t.Errorf("-parallel -2: %v", err)
	}
	// -parallel is taken over what the file says, and the blob is made all the same.
	if err := cmdCreate([]string{"-parallel", "2", "-jobs", writeJobs(t, jobsFile{Credentials: credentials, Parallel: 33, Jobs: []job{{Folder: folder, Out: "s3://web/two.blob"}}})}); err != nil {
		t.Errorf("-parallel 2 over a wrong \"parallel\": %v", err)
	}

	// With recurse the folders inside go in too, named by their path.
	deep := folderOf(t, map[string]string{"top.txt": "top"})
	os.MkdirAll(filepath.Join(deep, "one", "two"), 0o755)
	os.WriteFile(filepath.Join(deep, "one", "two", "low.txt"), []byte("low"), 0o644)
	all := filepath.Join(t.TempDir(), "all.blob")
	var warned string
	captured(t, &os.Stdout, func() {
		warned = captured(t, &os.Stderr, func() {
			if err := cmdCreate([]string{"-jobs", writeJobs(t, jobsFile{Recurse: true, Jobs: []job{{Folder: deep, Out: all}}})}); err != nil {
				t.Error(err)
			}
		})
	})
	if b, err := mskblob.Open(all); err != nil {
		t.Error(err)
	} else {
		if ok := b.GetByURL("one/two/low.txt") != nil; !ok || len(b.Items()) != 2 || warned != "" {
			t.Errorf("recurse: %d entries, one/two/low.txt there: %v, stderr %q", len(b.Items()), ok, warned)
		}
		b.Close()
	}

	// Without nocase the blobs tell case apart.
	plain := filepath.Join(t.TempDir(), "plain.blob")
	captured(t, &os.Stdout, func() {
		if err := cmdCreate([]string{"-jobs", writeJobs(t, jobsFile{Jobs: []job{{Folder: folder, Out: plain}}})}); err != nil {
			t.Error(err)
		}
	})
	if h, err := mskblob.ReadHeader(plain); err != nil || h.NoCase {
		t.Errorf("a jobs file without nocase: header %+v, %v", h, err)
	}

	// -credentials wins over the file's, which may be relative to the jobs file.
	jobs := writeJobs(t, jobsFile{Credentials: "missing.json", Jobs: []job{good}})
	if err := cmdCreate([]string{"-jobs", jobs}); err == nil || !strings.Contains(err.Error(), filepath.Join(filepath.Dir(jobs), "missing.json")) {
		t.Errorf("a relative credentials file: %v", err)
	}
	captured(t, &os.Stdout, func() {
		if err := cmdCreate([]string{"-jobs", jobs, "-credentials", credentials}); err != nil {
			t.Error(err)
		}
	})
	if _, ok := s.objects["/bucket/good.blob"]; !ok {
		t.Error("the job was not done")
	}
}

func TestProgressText(t *testing.T) {
	const mib = 1 << 20
	for _, c := range []struct {
		stored, size int64
		elapsed      time.Duration
		want         string
	}{
		{0, 4309 * mib, 0, "uploaded 0 of 4309 MiB (0%)"},
		{48 * mib, 4309 * mib, 24 * time.Second, "uploaded 48 of 4309 MiB (1%), 2.00 MiB/s, 35m31s left"},
		{100 * mib, 100 * mib, 50 * time.Second, "uploaded 100 of 100 MiB (100%), 2.00 MiB/s"},
		{120 * mib, 100 * mib, 60 * time.Second, "uploaded 120 of 100 MiB (100%), 2.00 MiB/s"},
	} {
		got := progressText(c.stored, c.size, c.elapsed)
		if strings.TrimRight(got, " ") != c.want {
			t.Errorf("progressText(%d, %d, %s) = %q, want %q", c.stored, c.size, c.elapsed, got, c.want)
		}
		if len(got) < 72 {
			t.Errorf("progressText(%d, %d, %s) is %d wide: a shorter line leaves the end of a longer one", c.stored, c.size, c.elapsed, len(got))
		}
	}
}
