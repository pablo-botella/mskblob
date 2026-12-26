package main

import (
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/pablo-botella/mskblob/internal/remote"
)

// urlsConfig is the "urls" of a cluster file: addresses made up by an application,
// each one standing for a file of the cluster, and each one served only to whom, until
// when and as many times as the application said.
//
// They are rows of a table of a MySQL database that the application writes. Of them
// serve only changes how many times each was served, and its log.
type urlsConfig struct {
	Base    string            `json:"base"`    // what the addresses begin with: /base/k
	MySQL   *mysqlConfig      `json:"mysql"`   // the database
	Table   string            `json:"table"`   // the table
	Columns map[string]string `json:"columns"` // its columns, when they are not called as below
}

// The columns of the table of addresses, by the names they have unless "columns"
// says otherwise.
var urlColumns = []string{
	"id",       // what tells a row from every other; a number
	"k",        // the address after the base, as the application made it up
	"v",        // the file of the cluster it stands for: /route/name
	"active",   // not 0 for the row to count at all
	"cookie",   // name=value the request must carry; NULL or empty = none asked for
	"tsexpire", // Unix seconds after which it is no longer served; NULL or 0 = never
	"maxserve", // how many times it may be served; NULL = any number
	"served",   // how many times it was: written by serve
	"log",      // a line for each time, and for each refusal of who had the cookie: written by serve
}

// checkURLs checks the "urls" of a cluster.
func (g *cluster) checkURLs() error {
	u := g.URLs
	if u == nil {
		return nil
	}
	// With no base it has no addresses of its own: it is only the database, and
	// what else they share, of those of the virtual servers.
	shared := false
	for _, h := range g.Hosts {
		shared = shared || h.URLs != nil
	}
	switch {
	case u.Base == "" && shared:
	case !strings.HasPrefix(u.Base, "/") || !strings.HasSuffix(u.Base, "/") || len(u.Base) < 3 || strings.Contains(u.Base, "//"):
		return errors.New(`"urls" takes "base", what its addresses begin with, between slashes: "/d/"`)
	case !identifier.MatchString(u.Table):
		return errors.New(`"urls" takes "table", named with letters, digits and _`)
	}
	switch {
	case u.MySQL == nil || u.MySQL.Addr == "" || u.MySQL.DB == "" || u.MySQL.User == "":
		return errors.New(`"urls" takes "mysql", the database its table is in: "addr" (host:port), "db" and "user"`)
	case u.Table != "" && !identifier.MatchString(u.Table):
		return errors.New(`"urls" takes "table", named with letters, digits and _`)
	}
	for name := range g.Routes {
		if u.Base == "" || strings.HasPrefix(name, "//") {
			continue
		}
		if strings.HasPrefix(name+"/", u.Base) || strings.HasPrefix(u.Base, name+"/") {
			return fmt.Errorf(`"urls": the base %q and the route %q are one inside the other`, u.Base, name)
		}
	}
	return checkColumns(u.Columns)
}

// checkColumns checks the names a table of addresses gives its columns.
func checkColumns(named map[string]string) error {
	known := map[string]bool{}
	for _, c := range urlColumns {
		known[c] = true
	}
	for c, name := range named {
		if !known[c] {
			return fmt.Errorf(`"urls": "columns" has no %q: they are %s`, c, strings.Join(urlColumns, ", "))
		}
		if !identifier.MatchString(name) {
			return fmt.Errorf(`"urls": the column %q is named with letters, digits and _`, c)
		}
	}
	return nil
}

// openMySQL gets a MySQL database ready to be asked.
func openMySQL(m *mysqlConfig) (*sql.DB, error) {
	password, err := remote.Secret("password", m.Password, m.PasswordB64, m.PasswordEnv, m.PasswordEnvB64)
	if err != nil {
		return nil, fmt.Errorf(`"mysql": %w`, err)
	}
	cfg := mysql.NewConfig()
	cfg.Net, cfg.Addr, cfg.DBName, cfg.User, cfg.Passwd = "tcp", m.Addr, m.DB, m.User, password
	cfg.Timeout, cfg.ReadTimeout, cfg.WriteTimeout = 5*time.Second, 10*time.Second, 10*time.Second
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, fmt.Errorf(`"mysql": %w`, err)
	}
	db := sql.OpenDB(connector)
	db.SetConnMaxLifetime(3 * time.Minute)
	db.SetMaxOpenConns(16)
	return db, nil
}

// links is the table of addresses, ready to be asked.
type links struct {
	db    *sql.DB
	base  string
	where string

	find  string // the rows of an address that count
	count string // one more time served, if it still may be
	note  string // a line more in the log
}

// openLinks gets ready the addresses the cluster says it has; nil when it has none.
//
// byHost are those of the virtual servers that have them, by domain. All of them
// are asked of one database, which db is: closing it closes them all.
func (g *cluster) openLinks() (own *links, byHost map[string]*links, db *sql.DB, err error) {
	u := g.URLs
	if u == nil {
		return nil, nil, nil, nil
	}
	if db, err = openMySQL(u.MySQL); err != nil {
		return nil, nil, nil, fmt.Errorf(`"urls": %w`, err)
	}
	// Asked once now, so that a table or a column that is not there is told when
	// the server starts and not to the first that asks.
	open := func(base, table string, columns map[string]string) (*links, error) {
		l := newLinks(db, base, table, columns)
		l.where = fmt.Sprintf("the table %s of the MySQL database %s at %s", table, u.MySQL.DB, u.MySQL.Addr)
		if _, err := l.rows(""); err != nil {
			return nil, fmt.Errorf(`"urls": %s: %w`, l.where, err)
		}
		return l, nil
	}
	if u.Base != "" {
		if own, err = open(u.Base, u.Table, u.Columns); err != nil {
			db.Close()
			return nil, nil, nil, err
		}
	}
	byHost = map[string]*links{}
	for domain, h := range g.Hosts {
		if h.URLs == nil {
			continue
		}
		table, columns := h.URLs.Table, h.URLs.Columns
		if table == "" {
			table = u.Table
		}
		if columns == nil {
			columns = u.Columns
		}
		if byHost[domain], err = open(h.URLs.Base, table, columns); err != nil {
			db.Close()
			return nil, nil, nil, fmt.Errorf("host %q: %w", domain, err)
		}
	}
	return own, byHost, db, nil
}

// newLinks writes the queries of a table of addresses, with its columns called as
// they are.
func newLinks(db *sql.DB, base, table string, named map[string]string) *links {
	c := func(name string) string {
		if n := named[name]; n != "" {
			name = n
		}
		return "`" + name + "`"
	}
	t := "`" + table + "`"
	return &links{
		db:   db,
		base: base,
		// log is asked for only so that a table without it is told at once.
		find: fmt.Sprintf("SELECT %s, %s, %s, %s, %s, %s, %s IS NULL FROM %s WHERE %s = ? AND %s <> 0 ORDER BY %s",
			c("id"), c("v"), c("cookie"), c("tsexpire"), c("maxserve"), c("served"), c("log"), t, c("k"), c("active"), c("id")),
		// One statement: of two requests for the last time a row may be served,
		// one changes the row and the other does not.
		count: fmt.Sprintf("UPDATE %s SET %s = %s + 1, %s = CONCAT(COALESCE(%s, ''), ?) WHERE %s = ? AND %s <> 0 AND (%s IS NULL OR %s < %s)",
			t, c("served"), c("served"), c("log"), c("log"), c("id"), c("active"), c("maxserve"), c("served"), c("maxserve")),
		note: fmt.Sprintf("UPDATE %s SET %s = CONCAT(COALESCE(%s, ''), ?) WHERE %s = ?", t, c("log"), c("log"), c("id")),
	}
}

func (l *links) close() { l.db.Close() }

// link is a row of the table.
type link struct {
	id      int64
	file    string
	cookie  string
	expires int64 // 0 = never
	max     int64 // -1 = any number of times
	served  int64
}

func (l *links) rows(k string) ([]link, error) {
	rows, err := l.db.Query(l.find, k)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []link
	for rows.Next() {
		var (
			ln           link
			cookie       sql.NullString
			expires, max sql.NullInt64
			nolog        bool
		)
		if err := rows.Scan(&ln.id, &ln.file, &cookie, &expires, &max, &ln.served, &nolog); err != nil {
			return nil, err
		}
		ln.cookie, ln.expires, ln.max = strings.TrimSpace(cookie.String), expires.Int64, -1
		if max.Valid {
			ln.max = max.Int64
		}
		out = append(out, ln)
	}
	return out, rows.Err()
}

// carries tells whether a request has the cookie a row asks for.
func (ln link) carries(r *http.Request) bool {
	if ln.cookie == "" {
		return true
	}
	name, value, _ := strings.Cut(ln.cookie, "=")
	c, err := r.Cookie(strings.TrimSpace(name))
	return err == nil && c.Value == strings.TrimSpace(value)
}

// starts tells whether a request asks for a file from its beginning, which is what
// counts as serving it once. A request for a later stretch goes on with one that
// was counted already: a download taken up again, or a reader that asks in pieces.
// A HEAD gives no file and is never counted.
func starts(r *http.Request) bool {
	if r.Method == http.MethodHead {
		return false
	}
	rng := strings.TrimSpace(r.Header.Get("Range"))
	if rng == "" {
		return true
	}
	spec, ok := strings.CutPrefix(rng, "bytes=")
	if !ok {
		return true // not a range that will be honoured
	}
	for _, part := range strings.Split(spec, ",") {
		if from, _, _ := strings.Cut(strings.TrimSpace(part), "-"); strings.TrimLeft(from, "0") == "" && from != "" {
			return true
		}
	}
	return false
}

// asker is who a request comes from, for the log.
func asker(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if f := r.Header.Get("X-Forwarded-For"); f != "" {
		if len(f) > 100 {
			f = f[:100]
		}
		// What a proxy says, or what whoever asks says of itself: told apart.
		host += " forwarded-for " + strings.Map(func(c rune) rune {
			if c < ' ' || c > '~' {
				return '?'
			}
			return c
		}, f)
	}
	return host
}

func logLine(r *http.Request, what string) string {
	return time.Now().UTC().Format(time.RFC3339) + " " + asker(r) + " " + what + "\n"
}

// serveLink answers a request for an address. Whatever is wrong with it — unknown,
// no longer active, not this cookie, past its time, served as many times as it
// could be — the answer is the same, 404: nothing is told to who should not have it.
//
// find says which file of the cluster one of an address is.
func (s *server) serveLink(w http.ResponseWriter, r *http.Request, l *links, k string, find func(file string) (route, name string, ok bool)) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	fail := func(err error) {
		fmt.Fprintf(os.Stderr, "urls: %v\n", err)
		http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
	}
	if k == "" {
		http.NotFound(w, r)
		return
	}
	rows, err := l.rows(k)
	if err != nil {
		fail(err)
		return
	}
	// Of the rows of the address, one that asks for the cookie this request has
	// goes before one that asks for none.
	var mine []link
	for _, ln := range rows {
		if ln.cookie != "" && ln.carries(r) {
			mine = append(mine, ln)
		}
	}
	for _, ln := range rows {
		if ln.cookie == "" {
			mine = append(mine, ln)
		}
	}
	now, begins, head := time.Now().Unix(), starts(r), r.Method == http.MethodHead
	for _, ln := range mine {
		refused := ""
		switch {
		case ln.expires != 0 && now >= ln.expires:
			refused = "expired"
		case (begins || head) && ln.max >= 0 && ln.served >= ln.max:
			refused = "exhausted"
		case !begins && !head && ln.served == 0:
			refused = "not begun" // a later stretch of what was never served from its beginning
		}
		if refused == "" && begins {
			res, err := l.db.Exec(l.count, logLine(r, "served"), ln.id)
			if err != nil {
				fail(err)
				return
			}
			if n, _ := res.RowsAffected(); n == 0 {
				refused = "exhausted" // another request took the last time, or it is no longer active
			}
		}
		if refused != "" {
			if _, err := l.db.Exec(l.note, logLine(r, refused), ln.id); err != nil {
				fmt.Fprintf(os.Stderr, "urls: %v\n", err)
			}
			continue
		}
		route, name, ok := find(ln.file)
		if !ok || name == "" {

			fmt.Fprintf(os.Stderr, "urls: %s stands for %q, which is under no route of the cluster\n", k, ln.file)
			http.NotFound(w, r)
			return
		}
		// Kept as a file, under its own name and not the address's, and by nobody
		// on the way.
		w.Header().Set("Content-Disposition", `attachment; filename="`+strings.Map(func(c rune) rune {
			if c < ' ' || c > '~' || c == '"' || c == '\\' {
				return '_'
			}
			return c
		}, path.Base(name))+`"`)
		w.Header().Set("Cache-Control", "private, no-store")
		s.serveFile(w, r, route, name)
		return
	}
	http.NotFound(w, r)
}
