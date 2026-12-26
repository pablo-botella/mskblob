package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

// grant is who may ask a served cluster for files, and for which of them.
type grant struct {
	Name   string   `json:"name"`
	SHA256 string   `json:"token_sha256"` // in the cluster file: the SHA-256 of the token, never the token
	Routes []string `json:"routes"`       // the routes it may read; none said = all of them

	routes map[string]bool // nil = all
}

// may tells whether a grant reaches a route.
func (t *grant) may(route string) bool { return t.routes == nil || t.routes[route] }

// reach leaves the routes of a grant ready to be asked about.
func (t *grant) reach() {
	if t.Routes == nil {
		return
	}
	t.routes = map[string]bool{}
	for _, r := range t.Routes {
		t.routes[r] = true
	}
}

// tokens is the "tokens" of a cluster file: where the tokens serve takes are. It is
// either a list of them, written there, or a table of keys and values in a
// database, SQLite or MySQL, that something else keeps.
type tokens struct {
	List []grant // the cluster file itself: name, SHA-256 of the token, routes

	SQLite string       `json:"sqlite"` // a SQLite file
	MySQL  *mysqlConfig `json:"mysql"`  // or a MySQL database
	Table  string       `json:"table"`  // the table
	K      string       `json:"k"`      // its column of keys: the token
	V      string       `json:"v"`      // its column of values: text with JSON, {"name":..,"routes":[..]}
	Hashed bool         `json:"hashed"` // k holds the SHA-256 of the token, in hex, instead of the token

	listed bool
}

// mysqlConfig is how a MySQL database is reached. The password may be given as the
// keys of a credentials profile are: as it is, in base64, or by the name of the
// environment variable holding it, either way.
type mysqlConfig struct {
	Addr           string `json:"addr"` // host:port
	DB             string `json:"db"`
	User           string `json:"user"`
	Password       string `json:"password"`
	PasswordB64    string `json:"password_b64"`
	PasswordEnv    string `json:"password_env"`
	PasswordEnvB64 string `json:"password_env_b64"`
}

func (t *tokens) UnmarshalJSON(b []byte) error {
	if b = bytes.TrimSpace(b); len(b) > 0 && b[0] == '[' {
		t.listed = true
		return strictJSON(b, &t.List)
	}
	type plain tokens // without this method
	return strictJSON(b, (*plain)(t))
}

func strictJSON(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// identifier is what a table or a column may be called here: it goes into a query
// as it is.
var identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// checkTokens checks the "tokens" of a cluster, whichever of its forms it has.
func (g *cluster) checkTokens() error {
	t := g.Tokens
	if t == nil {
		return nil
	}
	if t.listed {
		return g.checkList()
	}
	switch {
	case (t.SQLite == "") == (t.MySQL == nil):
		return errors.New(`"tokens" is a list of tokens, or a table of them in one database: "sqlite" or "mysql"`)
	case !identifier.MatchString(t.Table) || !identifier.MatchString(t.K) || !identifier.MatchString(t.V):
		return errors.New(`"tokens" in a database takes "table", "k" and "v": the table and its columns of keys and values, named with letters, digits and _`)
	}
	if t.SQLite != "" {
		t.SQLite = g.beside(t.SQLite)
		return nil
	}
	if t.MySQL.Addr == "" || t.MySQL.DB == "" || t.MySQL.User == "" {
		return errors.New(`"tokens": "mysql" takes "addr" (host:port), "db" and "user"`)
	}
	return nil
}

func (g *cluster) checkList() error {
	t := g.Tokens
	if len(t.List) == 0 {
		return errors.New(`"tokens" is empty: leave it out to serve whoever asks`)
	}
	sums, names := map[string]string{}, map[string]bool{}
	for i := range t.List {
		e := &t.List[i]
		e.SHA256 = strings.ToLower(e.SHA256)
		switch raw, err := hex.DecodeString(e.SHA256); {
		case e.Name == "":
			return fmt.Errorf(`token %d has no "name"`, i+1)
		case names[e.Name]:
			return fmt.Errorf("there are two tokens named %q", e.Name)
		case err != nil || len(raw) != sha256.Size:
			return fmt.Errorf(`token %q: "token_sha256" is the SHA-256 of the token, 64 hex digits: mskblob-cluster token %s writes one`, e.Name, e.Name)
		case sums[e.SHA256] != "":
			return fmt.Errorf("tokens %q and %q are the same token", sums[e.SHA256], e.Name)
		}
		names[e.Name], sums[e.SHA256] = true, e.Name
		for _, r := range e.Routes {
			if _, ok := g.Routes[r]; !ok {
				return fmt.Errorf("token %q: the cluster has no route %q", e.Name, r)
			}
		}
		e.reach()
	}
	return nil
}

func sumOf(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// bearer returns the token a request carries, Authorization: Bearer.
func bearer(r *http.Request) (string, bool) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if token = strings.TrimSpace(token); !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return "", false
	}
	return token, true
}

// gate tells who a token is. A nil grant is a token nobody gave; an error, that it
// could not be found out.
type gate interface {
	who(token string) (*grant, error)
	what() string
	close()
}

// openGate gets ready what the cluster says about tokens; nil when it says nothing,
// and serve answers whoever asks.
func (g *cluster) openGate() (gate, error) {
	t := g.Tokens
	switch {
	case t == nil:
		return nil, nil
	case t.listed:
		l := listGate{}
		for i := range t.List {
			l[t.List[i].SHA256] = &t.List[i]
		}
		return l, nil
	}
	tg := &tableGate{hashed: t.Hashed, seen: map[string]seen{}}
	if t.SQLite != "" {
		if _, err := os.Stat(t.SQLite); err != nil {
			return nil, fmt.Errorf(`"tokens": %w`, err)
		}
		db, err := sql.Open("sqlite3", t.SQLite+"?_busy_timeout=5000&_query_only=1")
		if err != nil {
			return nil, fmt.Errorf(`"tokens": %w`, err)
		}
		tg.db, tg.where = db, fmt.Sprintf("the table %s of %s", t.Table, t.SQLite)
		tg.query = fmt.Sprintf("SELECT `%s` FROM `%s` WHERE `%s` = ? LIMIT 1", t.V, t.Table, t.K) // not "..": SQLite takes an unknown name in those for text
	} else {
		m := t.MySQL
		db, err := openMySQL(m)
		if err != nil {
			return nil, fmt.Errorf(`"tokens": %w`, err)
		}
		tg.db, tg.where = db, fmt.Sprintf("the table %s of the MySQL database %s at %s", t.Table, m.DB, m.Addr)
		tg.query = fmt.Sprintf("SELECT `%s` FROM `%s` WHERE `%s` = ? LIMIT 1", t.V, t.Table, t.K)
	}
	// Asked once now, so that a table that is not there is told when the server
	// starts and not to the first that asks.
	if _, err := tg.ask(""); err != nil {
		tg.close()
		return nil, fmt.Errorf(`"tokens": %s: %w`, tg.where, err)
	}
	return tg, nil
}

// listGate is the tokens written in the cluster file, by their SHA-256.
type listGate map[string]*grant

func (l listGate) who(token string) (*grant, error) { return l[sumOf(token)], nil }
func (l listGate) what() string                     { return fmt.Sprintf("to %d tokens", len(l)) }
func (l listGate) close()                           {}

// How long what a table said about a token is taken as still so, and how many
// tokens are remembered at most.
const (
	seenFor  = 30 * time.Second
	seenMost = 10000
)

// tableGate is the tokens of a table of keys and values: the key is the token and
// the value says who it is and what it reaches. The table is somebody else's and
// is only read.
type tableGate struct {
	db     *sql.DB
	query  string
	where  string
	hashed bool

	mu   sync.Mutex
	seen map[string]seen // by the SHA-256 of the token
}

type seen struct {
	g    *grant
	till time.Time
}

func (t *tableGate) what() string { return "to the tokens of " + t.where }
func (t *tableGate) close()       { t.db.Close() }

func (t *tableGate) who(token string) (*grant, error) {
	sum := sumOf(token)
	t.mu.Lock()
	s, ok := t.seen[sum]
	t.mu.Unlock()
	if ok && time.Now().Before(s.till) {
		return s.g, nil
	}
	key := token
	if t.hashed {
		key = sum
	}
	g, err := t.ask(key)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	if len(t.seen) >= seenMost {
		clear(t.seen)
	}
	t.seen[sum] = seen{g, time.Now().Add(seenFor)}
	t.mu.Unlock()
	return g, nil
}

// ask looks a key up in the table.
func (t *tableGate) ask(key string) (*grant, error) {
	var v sql.NullString
	switch err := t.db.QueryRow(t.query, key).Scan(&v); {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, err
	}
	g := &grant{}
	// What is not known in the value is somebody else's and is let be.
	if text := strings.TrimSpace(v.String); text != "" {
		if err := json.Unmarshal([]byte(text), g); err != nil {
			return nil, fmt.Errorf(`the value of a token is not JSON like {"name":"..","routes":[".."]}: %w`, err)
		}
	}
	if g.Name == "" {
		g.Name = "(unnamed)"
	}
	g.reach()
	return g, nil
}

// cmdToken makes a token and writes it, with what goes in the cluster file for it.
func cmdToken(args []string) error {
	if len(args) != 1 || args[0] == "" {
		return errors.New("token takes a name for who the token is given to: mskblob-cluster token <name>")
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	line, _ := json.Marshal(struct {
		Name   string `json:"name"`
		SHA256 string `json:"token_sha256"`
	}{args[0], sumOf(token)})
	fmt.Printf("token, for who asks (sent as \"Authorization: Bearer <token>\"; it is not kept anywhere):\n  %s\n"+
		"entry of \"tokens\" in the cluster file (add \"routes\":[..] to reach only some):\n  %s\n", token, line)
	return nil
}
