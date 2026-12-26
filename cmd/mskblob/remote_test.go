package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pablo-botella/mskblob"
)

// fakeStore answers like an S3-compatible store, by path, to whoever signs with
// the access key given. The signature itself is checked in test/msks3.
type fakeStore struct {
	mu      sync.Mutex
	access  string
	objects map[string][]byte
	etag    string

	// Uploads in parts: see resume_test.go.
	uploads  map[string]map[int][]byte
	refuse   int // the part that is refused; 0 = none
	partsPut int
}

func (s *fakeStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.access != "" && !strings.Contains(r.Header.Get("Authorization"), "Credential="+s.access+"/") {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if q := r.URL.Query(); q.Has("uploads") || q.Has("uploadId") {
		s.multipart(w, r)
		return
	}
	if r.Method == http.MethodPut {
		s.objects[r.URL.Path], _ = io.ReadAll(r.Body)
		s.etag = `"put"`
		w.Header().Set("ETag", s.etag)
		return
	}
	data, ok := s.objects[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("ETag", s.etag)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
}

// remoteSetup puts a blob holding the given text in a store, writes a credentials
// file with profiles for it and clears the environment. The profile "bucket" has no
// bucket of its own: it is called like its id.
func remoteSetup(t *testing.T, access, text string) (s *fakeStore, endpoint, credentials string) {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "site.blob")
	if _, err := mskblob.Write(file, []mskblob.Item{
		{URL: "a.txt", Key: "/a", RestType: mskblob.Static, Content: strings.NewReader(text)},
		{Key: "/mskblob/auto/site.json", RestType: mskblob.MskBlobAuto | mskblob.Nomux, Content: strings.NewReader(`{"blobs":[{"base":"/"}]}`)},
	}, mskblob.Options{ID: "site-id"}); err != nil {
		t.Fatal(err)
	}
	s = &fakeStore{access: access, etag: `"v1"`, objects: map[string][]byte{"/bucket/dir/site.blob": mustRead(t, file)}}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	raw, _ := json.Marshal(map[string]remoteProfile{
		"web":    {Endpoint: srv.URL, Region: "auto", Bucket: "bucket", PathStyle: true, AccessKey: access, SecretKey: "the-secret"},
		"anon":   {Endpoint: srv.URL, Bucket: "bucket", PathStyle: true},
		"bucket": {Endpoint: srv.URL, Region: "auto", PathStyle: true, AccessKey: access, SecretKey: "the-secret"},
	})
	credentials = filepath.Join(dir, "credentials.json")
	if err := os.WriteFile(credentials, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envCredentials, "")
	return s, srv.URL, credentials
}

// remoteName is the blob of remoteSetup by its id: the profile "web", whose bucket is
// called something else.
const remoteName = "s3://web/dir/site.blob"

// captured returns what f writes to one of the standard streams.
func captured(t *testing.T, std **os.File, f func()) string {
	t.Helper()
	tmp, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	old := *std
	*std = tmp
	f()
	*std = old
	tmp.Close()
	return string(mustRead(t, tmp.Name()))
}

// info, list and dump read a blob in a store by the id of its profile, whichever way
// the credentials file is given.
func TestRemoteRead(t *testing.T) {
	_, _, credentials := remoteSetup(t, "AKEY", "from the store")
	blob := remoteName
	run := func(want string, f func([]string) error, args ...string) {
		t.Helper()
		var err error
		out := captured(t, &os.Stdout, func() { err = f(append([]string{"-blob", blob}, args...)) })
		if err != nil || !strings.Contains(out, want) {
			t.Errorf("%v: %v, output %q; want %q in it", args, err, out, want)
		}
	}
	run("site-id", cmdInfo, "-credentials", credentials)
	t.Setenv(envCredentials, credentials)
	run("site-id", cmdInfo)
	run("a.txt", cmdListing)
	run("from the store", cmdDump, "-file", "/a", "-stdout")

	// A profile that names no bucket stands for the one called like it.
	blob = "s3://bucket/dir/site.blob"
	run("from the store", cmdDump, "-file", "/a", "-stdout")
}

func TestRemoteErrors(t *testing.T) {
	_, _, credentials := remoteSetup(t, "AKEY", "x")
	dir := t.TempDir()
	typo := filepath.Join(dir, "typo.json")
	os.WriteFile(typo, []byte(`{"web": {"endpoint": "https://s3.example.com", "secret": "the-secret"}}`), 0o600)
	local := filepath.Join(dir, "local.blob")
	if _, err := mskblob.Write(local, []mskblob.Item{{URL: "a", Content: strings.NewReader("a")}}, mskblob.Options{}); err != nil {
		t.Fatal(err)
	}
	mf := filepath.Join(dir, "m.json")
	os.WriteFile(mf, []byte(`{"items":[{"url":"local.blob","src":"local.blob"}]}`), 0o644)
	conf := filepath.Join(dir, "serve.json")
	os.WriteFile(conf, []byte(`{"blobs":[{"file":"`+remoteName+`"}]}`), 0o644)

	for _, c := range []struct {
		f    func([]string) error
		args []string
		want string
	}{
		{cmdInfo, []string{"-blob", remoteName}, envCredentials},
		{cmdInfo, []string{"-blob", "s3://nope/dir/site.blob", "-credentials", credentials}, `no profile "nope"`},
		{cmdInfo, []string{"-blob", "s3://anon/dir/site.blob", "-credentials", credentials}, "403"},
		{cmdInfo, []string{"-blob", remoteName, "-credentials", typo}, `unknown field "secret"`},
		{cmdInfo, []string{"-blob", "s3://web", "-credentials", credentials}, "s3://id/key"},
		{cmdListing, []string{"-blob", "s3://web/none", "-credentials", credentials}, "404"},
		{cmdInfo, []string{"-blob", remoteName, "-profile", "web", "-credentials", credentials}, "-profile"},
		{cmdServe, []string{"-config", conf}, envCredentials},
		{cmdCreate, []string{"-manifest", mf, "-out", remoteName}, envCredentials},
		{cmdCreate, []string{"-manifest", mf, "-out", "s3://anon/x.blob", "-credentials", credentials}, "403"},
		{cmdDiff, []string{"-from", local, "-to", remoteName, "-out", filepath.Join(dir, "p")}, "-to takes a local file"},
		{cmdPatch, []string{"-from", remoteName, "-diff", local, "-out", filepath.Join(dir, "p")}, "-from takes a local file"},
	} {
		err := c.f(c.args)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: err = %v, want it to mention %q", c.args, err, c.want)
		} else if strings.Contains(err.Error(), "the-secret") {
			t.Errorf("%v: the error shows the secret: %v", c.args, err)
		}
	}
}

// serve mounts blobs of several stores and of the disk side by side: the same name
// in two stores is two ids.
func TestServeRemote(t *testing.T) {
	_, oneURL, _ := remoteSetup(t, "ONE", "from one")
	_, twoURL, credentials := remoteSetup(t, "TWO", "from two")
	raw, _ := json.Marshal(map[string]remoteProfile{
		"one": {Endpoint: oneURL, Region: "auto", Bucket: "bucket", PathStyle: true, AccessKey: "ONE", SecretKey: "s"},
		"two": {Endpoint: twoURL, Region: "auto", Bucket: "bucket", PathStyle: true, AccessKey: "TWO", SecretKey: "s"},
	})
	if err := os.WriteFile(credentials, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var cfg serveConfig
	if err := json.Unmarshal([]byte(`{"blobs":[
		{"file":"s3://one/dir/site.blob", "base":"/one/", "id":"site-id"},
		{"file":"s3://two/dir/site.blob", "base":"/two/"}]}`), &cfg); err != nil {
		t.Fatal(err)
	}
	cfg.credentials = credentials
	mux, closeBlobs, err := mountBlobs(cfg, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	defer closeBlobs()
	srv := httptest.NewServer(mux)
	defer srv.Close()
	for path, want := range map[string]string{"/one/a.txt": "from one", "/two/a.txt": "from two"} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || string(got) != want {
			t.Errorf("GET %s = %d %q, want %q", path, resp.StatusCode, got, want)
		}
	}

}

// -auto works over a store too: the blob brings its configuration, and the
// empty "file" is that same blob.
func TestServeAutoRemote(t *testing.T) {
	_, _, credentials := remoteSetup(t, "AKEY", "itself")
	b, err := openServedBlob(remoteName, remoteAccess{credentials: credentials})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	cfg, err := loadAutoConfig(b)
	if err != nil {
		t.Fatal(err)
	}
	mux, closeBlobs, err := mountBlobs(cfg, b, remoteName)
	if err != nil {
		t.Fatal(err)
	}
	defer closeBlobs()
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/a.txt", nil))
	if w.Code != 200 || w.Body.String() != "itself" {
		t.Errorf("GET /a.txt = %d %q", w.Code, w.Body)
	}
}

// A blob replaced in the store while it is served is not mixed with the old one,
// and the operator is told.
func TestServeRemoteChanged(t *testing.T) {
	big := strings.Repeat("x", 3<<20) // past the first block, which is in memory
	s, _, credentials := remoteSetup(t, "AKEY", big)
	b, err := openServedBlob(remoteName, remoteAccess{credentials: credentials})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	s.mu.Lock()
	s.etag = `"v2"`
	s.mu.Unlock()
	msg := captured(t, &os.Stderr, func() {
		if _, err := b.Bytes(b.GetByKey("/a")); err == nil {
			t.Error("a replaced blob was read")
		}
	})
	if !strings.Contains(msg, remoteName) || !strings.Contains(msg, "changed") || !strings.Contains(msg, "restart") {
		t.Errorf("stderr = %q", msg)
	}
}

// Each key of a profile may come as it is, in base64, or from a variable the
// profile names, either way; one way only, and a broken one is not "no key".
func TestProfileKeys(t *testing.T) {
	file := filepath.Join(t.TempDir(), "credentials.json")
	t.Setenv("T_ACCESS", "AKEY")
	t.Setenv("T_SECRET", "s3/cr+et==")
	t.Setenv("T_ACCESS_B64", "QUtFWQ==")
	t.Setenv("T_SECRET_B64", "czMvY3IrZXQ9PQo=") // encoded with the newline echo adds
	t.Setenv("T_EMPTY", "")
	load := func(fields string) (remoteProfile, error) {
		if err := os.WriteFile(file, []byte(`{"p": {"endpoint": "https://s3.example.com", `+fields+`}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		return loadProfile(remoteAccess{credentials: file}, "p")
	}
	for _, fields := range []string{
		`"access_key": "AKEY", "secret_key": "s3/cr+et=="`,
		`"access_key_b64": "QUtFWQ==", "secret_key_b64": "czMvY3IrZXQ9PQ=="`,
		`"access_key_env": "T_ACCESS", "secret_key_env": "T_SECRET"`,
		`"access_key_env_b64": "T_ACCESS_B64", "secret_key_env_b64": "T_SECRET_B64"`,
		`"access_key_env": "T_ACCESS", "secret_key_env_b64": "T_SECRET_B64"`,
	} {
		p, err := load(fields)
		if err != nil || p.AccessKey != "AKEY" || p.SecretKey != "s3/cr+et==" {
			t.Errorf("%s: %q, %q, %v", fields, p.AccessKey, p.SecretKey, err)
		}
	}
	if p, err := load(`"region": "auto"`); err != nil || p.AccessKey != "" || p.SecretKey != "" {
		t.Errorf("a profile without keys: %v", err)
	}
	for fields, want := range map[string]string{
		`"access_key": "AKEY", "access_key_env": "T_ACCESS"`:             "access_key is given more than once",
		`"secret_key_env": "T_SECRET", "secret_key_env_b64": "T_SECRET"`: "secret_key is given more than once",
		`"secret_key_env": "T_MISSING"`:                                  "T_MISSING is not set",
		`"secret_key_env_b64": "T_EMPTY"`:                                "T_EMPTY is not set",
		`"secret_key_env_b64": "T_SECRET"`:                               "T_SECRET is not valid base64",
		`"secret_key_b64": "Cg=="`:                                       "secret_key_b64 is empty",
		`"secret_key_b64": "s3cr-et"`:                                    "secret_key_b64 is not valid base64",
	} {
		_, err := load(fields)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", fields, err, want)
		} else if strings.Contains(err.Error(), "s3/cr") || strings.Contains(err.Error(), "s3cr-et") {
			t.Errorf("%s: the error shows the key: %v", fields, err)
		}
	}
}

// create -out s3:// stores the very blob it would have written to a file, and
// leaves the store alone when it skips, when -strict objects or when it cannot tell.
func TestCreateRemote(t *testing.T) {
	s, _, credentials := remoteSetup(t, "AKEY", "x")
	dir := t.TempDir()
	mf := timeProject(t, dir, "") // its id is pinned
	const name, path = "s3://web/new.blob", "/bucket/new.blob"
	create := func(args ...string) error {
		return cmdCreate(append([]string{"-manifest", mf}, args...))
	}
	remote := []string{"-out", name, "-credentials", credentials}
	with := func(args ...string) []string { return append(append([]string{}, remote...), args...) }

	local := filepath.Join(dir, "local.blob")
	if err := create("-out", local); err != nil {
		t.Fatal(err)
	}
	if err := create(with("-skip-unchanged")...); err != nil { // nothing there yet
		t.Fatal(err)
	}
	if !bytes.Equal(s.objects[path], mustRead(t, local)) {
		t.Fatal("the blob in the store is not the one written to a file")
	}

	// Already at that id: another date would make other bytes, but nothing is sent.
	if err := create(with("-skip-unchanged", "-time", "now")...); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(s.objects[path], mustRead(t, local)) {
		t.Error("-skip-unchanged uploaded a blob with the same id")
	}
	if err := create(with("-time", "now")...); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(s.objects[path], mustRead(t, local)) {
		t.Error("without -skip-unchanged the blob was not replaced")
	}

	delete(s.objects, path)
	if err := create(with("-strict")...); err == nil || !strings.Contains(err.Error(), "nothing was uploaded") {
		t.Errorf("-strict with nothing to verify against: %v", err)
	}
	s.access = "OTHER"
	if err := create(with("-skip-unchanged")...); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("-skip-unchanged with no permission to look: %v", err)
	}
	if _, ok := s.objects[path]; ok {
		t.Error("a create that failed left a blob in the store")
	}
}

// upload stores a blob file as it is, and nothing that is not a blob.
func TestUpload(t *testing.T) {
	s, _, credentials := remoteSetup(t, "AKEY", "x")
	dir := t.TempDir()
	local := filepath.Join(dir, "local.blob")
	if _, err := mskblob.Write(local, []mskblob.Item{{URL: "a.txt", Key: "/a", Content: strings.NewReader("local")}}, mskblob.Options{ID: "local-id"}); err != nil {
		t.Fatal(err)
	}
	notBlob := filepath.Join(dir, "notes.txt")
	os.WriteFile(notBlob, bytes.Repeat([]byte("not a blob "), 100), 0o644)
	const name, path = "s3://web/up/new.blob", "/bucket/up/new.blob"
	access := []string{"-credentials", credentials}

	out := captured(t, &os.Stdout, func() {
		if err := cmdUpload(append([]string{"-blob", local, "-out", name}, access...)); err != nil {
			t.Fatal(err)
		}
	})
	if !bytes.Equal(s.objects[path], mustRead(t, local)) || !strings.Contains(out, "local-id") {
		t.Errorf("the store has %d bytes; output %q", len(s.objects[path]), out)
	}
	// And it reads back from there.
	out = captured(t, &os.Stdout, func() {
		if err := cmdDump(append([]string{"-blob", name, "-file", "/a", "-stdout"}, access...)); err != nil {
			t.Error(err)
		}
	})
	if out != "local" {
		t.Errorf("read back %q", out)
	}

	before := len(s.objects)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-blob", local}, "-out"},
		{[]string{"-out", name}, "-blob"},
		{append([]string{"-blob", notBlob, "-out", name}, access...), "cannot read blob"},
		{append([]string{"-blob", filepath.Join(dir, "none.blob"), "-out", name}, access...), "cannot read blob"},
		{append([]string{"-blob", local, "-out", filepath.Join(dir, "copy.blob")}, access...), "must be s3://"},
		{append([]string{"-blob", name, "-out", name}, access...), "-blob takes a local file"},
		{[]string{"-blob", local, "-out", "s3://anon/other.blob", "-credentials", credentials}, "403"},
		{[]string{"-blob", local, "-out", "s3://web/other.blob"}, envCredentials},
	} {
		if err := cmdUpload(c.args); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: err = %v, want %q", c.args, err, c.want)
		}
	}
	if len(s.objects) != before {
		t.Error("a refused upload left something in the store")
	}
}
