//go:build cgo

package main

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/pablo-botella/mskblob"
)

// schema is the version of the tables below. A database of another one is made
// again: all it holds comes out of the blobs.
const schema = 1

const tables = `
CREATE TABLE blobs (
	route     TEXT PRIMARY KEY,
	id        TEXT NOT NULL,
	files     INTEGER NOT NULL,
	bytes     INTEGER NOT NULL,
	nocase    INTEGER NOT NULL,
	time      INTEGER NOT NULL,
	location  TEXT NOT NULL,
	indexed   TEXT NOT NULL
) WITHOUT ROWID;
CREATE TABLE entries (
	route    TEXT NOT NULL,
	fold     TEXT NOT NULL,
	name     TEXT NOT NULL,
	served   INTEGER NOT NULL,
	size     INTEGER NOT NULL,
	crc32    INTEGER NOT NULL,
	offset   INTEGER NOT NULL,
	mime     TEXT NOT NULL,
	sha256   TEXT NOT NULL DEFAULT '',
	checked  TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (route, fold)
) WITHOUT ROWID;
CREATE TABLE folders (
	route    TEXT PRIMARY KEY,
	folder   TEXT NOT NULL,
	scanned  TEXT NOT NULL
) WITHOUT ROWID;
CREATE TABLE sources (
	route    TEXT NOT NULL,
	fold     TEXT NOT NULL,
	name     TEXT NOT NULL,
	size     INTEGER NOT NULL,
	crc32    INTEGER NOT NULL,
	sha256   TEXT NOT NULL DEFAULT '',
	error    TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (route, fold)
) WITHOUT ROWID;
`

// store is the index of a cluster: what every blob of it holds, so that a file is
// found, and read at its place in the blob, without the index of the blob being
// read again. It is made out of the blobs and can always be made again.
type store struct {
	db *sql.DB
}

// blobRow is what the index knows of the blob of a route.
type blobRow struct {
	Route    string
	ID       string
	Files    int64
	Bytes    int64
	NoCase   bool
	Time     int64
	Location string
	Indexed  string
}

// entry is a file of a blob.
type entry struct {
	Route   string
	Fold    string
	Name    string
	Served  bool
	Size    int64
	CRC32   uint32
	Offset  int64
	Mime    string
	SHA256  string
	Checked string
}

func openStore(path string) (*store, error) {
	// One connection: the settings below belong to it, and a second one would wait
	// on the first anyway.
	db, err := sql.Open("sqlite3", path+"?_busy_timeout=5000&_journal_mode=WAL&_synchronous=NORMAL")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &store{db: db}
	var have int
	if err := db.QueryRow("PRAGMA user_version").Scan(&have); err != nil {
		db.Close()
		return nil, fmt.Errorf("cannot open the index %q: %w", path, err)
	}
	if have != schema {
		for _, t := range []string{"blobs", "entries", "folders", "sources"} {
			if _, err := db.Exec("DROP TABLE IF EXISTS " + t); err != nil {
				db.Close()
				return nil, fmt.Errorf("index %q: %w", path, err)
			}
		}
		if _, err := db.Exec(tables + fmt.Sprintf("PRAGMA user_version = %d;", schema)); err != nil {
			db.Close()
			return nil, fmt.Errorf("index %q: %w", path, err)
		}
	}
	return s, nil
}

func (s *store) Close() error { return s.db.Close() }

func now() string { return time.Now().UTC().Format(time.RFC3339) }

// fold is how a name is looked up in a blob: as it is, or in lower case when the
// blob does not tell case.
func fold(name string, nocase bool) string {
	if nocase {
		return strings.ToLower(name)
	}
	return name
}

// blob returns what is known of the blob of a route; ok is false when it was never
// indexed.
func (s *store) blob(route string) (b blobRow, ok bool, err error) {
	err = s.db.QueryRow("SELECT route, id, files, bytes, nocase, time, location, indexed FROM blobs WHERE route = ?", route).
		Scan(&b.Route, &b.ID, &b.Files, &b.Bytes, &b.NoCase, &b.Time, &b.Location, &b.Indexed)
	if errors.Is(err, sql.ErrNoRows) {
		return b, false, nil
	}
	return b, err == nil, err
}

// routes lists the routes the index has.
func (s *store) routes() ([]string, error) {
	rows, err := s.db.Query("SELECT route FROM blobs ORDER BY route")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// forget removes all there is about a route.
func (s *store) forget(route string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, t := range []string{"blobs", "entries", "folders", "sources"} {
		if _, err := tx.Exec("DELETE FROM "+t+" WHERE route = ?", route); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// index replaces what is known of a route by the blob found there.
func (s *store) index(route, location string, h mskblob.Header, items []mskblob.Item) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, t := range []string{"blobs", "entries"} {
		if _, err := tx.Exec("DELETE FROM "+t+" WHERE route = ?", route); err != nil {
			return err
		}
	}
	ins, err := tx.Prepare("INSERT INTO entries (route, fold, name, served, size, crc32, offset, mime) VALUES (?, ?, ?, ?, ?, ?, ?, ?)")
	if err != nil {
		return err
	}
	defer ins.Close()
	var bytes int64
	for _, it := range items {
		// What a blob is asked for by is its url; an entry that has none is told
		// by its key, and is never served.
		name := it.URL
		if name == "" {
			name = it.Key
		}
		served := it.URL != "" && it.RestType&mskblob.Static != 0 && it.RestType&mskblob.Nomux == 0
		if _, err := ins.Exec(route, fold(name, h.NoCase), name, served, int64(it.Size), int64(it.CRC32), int64(it.Offset), it.Mime); err != nil {
			return fmt.Errorf("entry %q: %w", name, err)
		}
		bytes += int64(it.Size)
	}
	var t int64
	if !h.Time.IsZero() {
		t = h.Time.Unix()
	}
	if _, err := tx.Exec("INSERT INTO blobs (route, id, files, bytes, nocase, time, location, indexed) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
		route, h.ID, len(items), bytes, h.NoCase, t, location, now()); err != nil {
		return err
	}
	return tx.Commit()
}

const entryColumns = "route, fold, name, served, size, crc32, offset, mime, sha256, checked"

func scanEntry(row interface{ Scan(...any) error }) (e entry, err error) {
	var crc int64
	err = row.Scan(&e.Route, &e.Fold, &e.Name, &e.Served, &e.Size, &crc, &e.Offset, &e.Mime, &e.SHA256, &e.Checked)
	e.CRC32 = uint32(crc)
	return e, err
}

// entry finds a file of a route by its name, folded as its blob takes names.
func (s *store) entry(route, folded string) (e entry, ok bool, err error) {
	e, err = scanEntry(s.db.QueryRow("SELECT "+entryColumns+" FROM entries WHERE route = ? AND fold = ?", route, folded))
	if errors.Is(err, sql.ErrNoRows) {
		return e, false, nil
	}
	return e, err == nil, err
}

// entries calls f with the files the query finds, in the order of the blobs: by
// route and then by where they are in it.
func (s *store) entries(where string, args []any, f func(entry) error) error {
	q := "SELECT " + entryColumns + " FROM entries"
	if where != "" {
		q += " WHERE " + where
	}
	rows, err := s.db.Query(q+" ORDER BY route, offset, fold", args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return err
		}
		if err := f(e); err != nil {
			return err
		}
	}
	return rows.Err()
}
