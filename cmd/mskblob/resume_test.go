package main

import (
	"bytes"
	"crypto/md5"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/pablo-botella/mskblob"
)

// multipart answers the requests of an upload in parts, as a store does.
func (s *fakeStore) multipart(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	id := q.Get("uploadId")
	if r.Method == http.MethodPost && q.Has("uploads") {
		if s.uploads == nil {
			s.uploads = map[string]map[int][]byte{}
		}
		id = fmt.Sprintf("upload-%d", len(s.uploads)+s.partsPut)
		s.uploads[id] = map[int][]byte{}
		fmt.Fprintf(w, `<InitiateMultipartUploadResult><UploadId>%s</UploadId></InitiateMultipartUploadResult>`, id)
		return
	}
	parts, ok := s.uploads[id]
	if !ok {
		w.WriteHeader(404)
		io.WriteString(w, `<Error><Code>NoSuchUpload</Code></Error>`)
		return
	}
	tag := func(b []byte) string { return fmt.Sprintf(`"%x"`, md5.Sum(b)) }
	switch r.Method {
	case http.MethodPut:
		n, _ := strconv.Atoi(q.Get("partNumber"))
		if n == s.refuse {
			w.WriteHeader(403)
			return
		}
		parts[n], _ = io.ReadAll(r.Body)
		s.partsPut++
		w.Header().Set("ETag", tag(parts[n]))
	case http.MethodGet:
		var numbers []int
		for n := range parts {
			numbers = append(numbers, n)
		}
		slices.Sort(numbers)
		io.WriteString(w, `<ListPartsResult><IsTruncated>false</IsTruncated>`)
		for _, n := range numbers {
			fmt.Fprintf(w, `<Part><PartNumber>%d</PartNumber><ETag>%s</ETag><Size>%d</Size></Part>`, n, strings.ReplaceAll(tag(parts[n]), `"`, "&quot;"), len(parts[n]))
		}
		io.WriteString(w, `</ListPartsResult>`)
	case http.MethodDelete:
		delete(s.uploads, id)
		w.WriteHeader(204)
	case http.MethodPost:
		body, _ := io.ReadAll(r.Body)
		var doc struct {
			Part []struct {
				PartNumber int
				ETag       string
			}
		}
		if err := xml.Unmarshal(body, &doc); err != nil {
			w.WriteHeader(400)
			return
		}
		var whole []byte
		for _, p := range doc.Part {
			if p.ETag != tag(parts[p.PartNumber]) {
				w.WriteHeader(400)
				return
			}
			whole = append(whole, parts[p.PartNumber]...)
		}
		s.objects[r.URL.Path], s.etag = whole, `"whole"`
		delete(s.uploads, id)
		io.WriteString(w, `<CompleteMultipartUploadResult><ETag>&quot;whole&quot;</ETag></CompleteMultipartUploadResult>`)
	}
}

// A job whose upload was cut is gone on with by the next run, which sends only the
// parts the store lacks; the file that remembers it is gone when nothing is left.
func TestCreateJobsResume(t *testing.T) {
	s, _, credentials := remoteSetup(t, "AKEY", "x")
	uploadPartSize = 1024
	t.Cleanup(func() { uploadPartSize = 0 })
	folder := folderOf(t, map[string]string{
		"a.txt": strings.Repeat("first file. ", 250),
		"b.txt": strings.Repeat("second file. ", 250),
		"c.txt": strings.Repeat("third file. ", 250),
	})
	const out = "s3://web/months/2401.blob"
	jobs := writeJobs(t, jobsFile{Credentials: credentials, Parallel: 1, Resume: "going.json", Jobs: []job{{Folder: folder, Out: out}}})
	state := filepath.Join(filepath.Dir(jobs), "going.json")

	s.refuse = 6
	if err := cmdCreate([]string{"-jobs", jobs}); err == nil || !strings.Contains(err.Error(), "part 6") {
		t.Fatalf("the part refused went unnoticed: %v", err)
	}
	var kept resumeFile
	if err := json.Unmarshal(mustRead(t, state), &kept); err != nil {
		t.Fatal(err)
	}
	if kept.Uploads[out].UploadID == "" || len(s.uploads) != 1 || s.partsPut != 4 {
		t.Fatalf("after the failure: %+v kept, %d uploads in the store, %d parts there", kept.Uploads, len(s.uploads), s.partsPut)
	}
	if _, ok := s.objects["/bucket/months/2401.blob"]; ok {
		t.Fatal("the blob is in the store after a failed job")
	}

	// Again: parts 2 to 5 are there.
	s.refuse, s.partsPut = 0, 0
	if err := cmdCreate([]string{"-jobs", jobs}); err != nil {
		t.Fatal(err)
	}
	raw, ok := s.objects["/bucket/months/2401.blob"]
	if !ok || len(s.uploads) != 0 {
		t.Fatalf("after going on: blob stored %t, %d uploads left", ok, len(s.uploads))
	}
	total := (len(raw) + 1023) / 1024
	if s.partsPut != total-4 {
		t.Errorf("%d parts sent to finish a blob of %d, 4 of them already there", s.partsPut, total)
	}
	var after resumeFile
	if err := json.Unmarshal(mustRead(t, state), &after); err != nil {
		t.Fatal(err)
	}
	if len(after.Uploads) != 0 || after.Done[out].ID == "" {
		t.Errorf("after going on the file keeps %+v uploads and %+v blobs made", after.Uploads, after.Done)
	}
	file := filepath.Join(t.TempDir(), "back.blob")
	if err := os.WriteFile(file, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := mskblob.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if it := b.GetByURL("c.txt"); it == nil || len(b.Items()) != 3 {
		t.Errorf("the blob gone on with has %d items", len(b.Items()))
	}

	// A third run finds the blob made and leaves it alone.
	s.partsPut = 0
	if err := cmdCreate([]string{"-jobs", jobs}); err != nil || s.partsPut != 0 || !bytes.Equal(s.objects["/bucket/months/2401.blob"], raw) {
		t.Errorf("a run with the blob made: %v, %d parts sent", err, s.partsPut)
	}
	// -force makes it again, with another id.
	if err := cmdCreate([]string{"-force", "-jobs", jobs}); err != nil || s.partsPut != total || bytes.Equal(s.objects["/bucket/months/2401.blob"], raw) {
		t.Errorf("-force: %v, %d parts sent of %d", err, s.partsPut, total)
	}
	// And so does a blob that is no longer the one that was made, or is not there.
	s.partsPut = 0
	s.objects["/bucket/months/2401.blob"] = raw // the one of before: another id
	if err := cmdCreate([]string{"-jobs", jobs}); err != nil || s.partsPut != total {
		t.Errorf("a blob replaced by another: %v, %d parts sent of %d", err, s.partsPut, total)
	}
	s.partsPut = 0
	delete(s.objects, "/bucket/months/2401.blob")
	if err := cmdCreate([]string{"-jobs", jobs}); err != nil || s.partsPut != total {
		t.Errorf("a blob removed: %v, %d parts sent of %d", err, s.partsPut, total)
	}
	if err := cmdCreate([]string{"-force", "-manifest", "m.json", "-out", "x.blob"}); err == nil || !strings.Contains(err.Error(), "-force is for -jobs") {
		t.Errorf("-force without -jobs: %v", err)
	}
}
