package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sync"
	"time"
)

// resumeFile is the file a jobs file names in "resume": what the next run of the
// jobs needs to not do again what is done. By the blob they make, it holds the
// uploads that were begun and not finished, to go on with them instead of sending
// everything again, and the blobs that were finished, to leave them alone.
//
// Of an upload it holds what the store gave to tell it from another and nothing
// else: the parts themselves are in the store, which is asked for them. Of a blob
// that was finished it holds its id, and the blob is left alone only while the one
// found in its place has that id.
//
// It is written whole each time, to another name that then takes its place, so it
// is never found half written.
type resumeFile struct {
	mu      sync.Mutex
	path    string
	Uploads map[string]resumeEntry `json:"uploads,omitempty"`
	Done    map[string]resumeDone  `json:"done,omitempty"`
}

type resumeDone struct {
	ID       string `json:"id"`       // of the blob
	Finished string `json:"finished"` // RFC 3339, for whoever reads the file
}

type resumeEntry struct {
	UploadID string `json:"upload_id"`
	Began    string `json:"began"` // RFC 3339, for whoever reads the file
}

// openResume reads the file, which need not exist.
func openResume(path string) (*resumeFile, error) {
	r := &resumeFile{path: path, Uploads: map[string]resumeEntry{}, Done: map[string]resumeDone{}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, r); err != nil {
		return nil, fmt.Errorf("%q: %w", path, err)
	}
	if r.Uploads == nil {
		r.Uploads = map[string]resumeEntry{}
	}
	if r.Done == nil {
		r.Done = map[string]resumeDone{}
	}
	return r, nil
}

// madeID is the id of the blob that was finished under that name, or empty.
func (r *resumeFile) madeID(out string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.Done[out].ID
}

// id is the upload begun for a blob, or empty.
func (r *resumeFile) id(out string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.Uploads[out].UploadID
}

// began keeps the upload just begun for a blob.
func (r *resumeFile) began(out, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Uploads[out] = resumeEntry{UploadID: id, Began: time.Now().Format(time.RFC3339)}
	return r.save()
}

// finished keeps the blob that was made, with its id, and forgets its upload.
func (r *resumeFile) finished(out, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.Uploads, out)
	r.Done[out] = resumeDone{ID: id, Finished: time.Now().Format(time.RFC3339)}
	return r.save()
}

func (r *resumeFile) save() error {
	if len(r.Uploads) == 0 && len(r.Done) == 0 {
		if err := os.Remove(r.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	tmp := r.path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, r.path)
}
