package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pablo-botella/mskblob/internal/remote"
	"github.com/pablo-botella/upinpfx"
)

// pfxSettings is the file of a folder of certificates that says how its files are
// opened: certs.json. A password is given as the keys of a credentials profile
// are, and best by the name of the environment variable that holds it.
type pfxSettings struct {
	pfxPassword
	Files map[string]pfxPassword `json:"files"` // the files that have a password of their own
}

type pfxPassword struct {
	Password       string `json:"password"`
	PasswordB64    string `json:"password_b64"`
	PasswordEnv    string `json:"password_env"`
	PasswordEnvB64 string `json:"password_env_b64"`
}

// secret returns the password; ok is false when none is said.
func (p pfxPassword) secret() (password string, ok bool, err error) {
	if p == (pfxPassword{}) {
		return "", false, nil
	}
	password, err = remote.Secret("password", p.Password, p.PasswordB64, p.PasswordEnv, p.PasswordEnvB64)
	return password, true, err
}

// pfxSettingsName is the file of a folder of certificates that is not one.
const pfxSettingsName = "certs.json"

// pfxCert is a certificate of the folder, with the domains it is for.
type pfxCert struct {
	cert  *tls.Certificate
	leaf  *x509.Certificate
	names []string
}

// pfxFolder is a folder of PKCS#12 files, each with one or more certificates and
// their keys, that something else writes: issues, renews and leaves there. Nothing
// says which certificate is for which domain: each one says the domains it is for.
// When a file of the folder changes, or one is added or taken away, they are all
// read again.
type pfxFolder struct {
	dir string

	mu     sync.Mutex
	have   []pfxCert
	stamp  string
	read   bool
	looked time.Time
}

// stampNow tells one state of the folder from the next.
func (f *pfxFolder) stampNow() (string, []string, error) {
	entries, err := os.ReadDir(f.dir)
	if err != nil {
		return "", nil, err
	}
	var (
		b     strings.Builder
		files []string
	)
	for _, e := range entries {
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if e.IsDir() || (ext != ".pfx" && ext != ".p12" && e.Name() != pfxSettingsName) {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			return "", nil, err
		}
		fmt.Fprintf(&b, "%s %d %d;", e.Name(), fi.Size(), fi.ModTime().UnixNano())
		if e.Name() != pfxSettingsName {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)
	return b.String(), files, nil
}

// load reads every certificate of the folder.
func (f *pfxFolder) load(files []string) ([]pfxCert, error) {
	var set pfxSettings
	switch raw, err := os.ReadFile(filepath.Join(f.dir, pfxSettingsName)); {
	case errors.Is(err, fs.ErrNotExist): // no passwords
	case err != nil:
		return nil, err
	default:
		if err := strictJSON(raw, &set); err != nil {
			return nil, fmt.Errorf("%s: %w", pfxSettingsName, err)
		}
	}
	all, _, err := set.secret()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", pfxSettingsName, err)
	}
	var out []pfxCert
	for _, name := range files {
		password := all
		if own, ok, err := set.Files[name].secret(); err != nil {
			return nil, fmt.Errorf("%s: %q: %w", pfxSettingsName, name, err)
		} else if ok {
			password = own
		}
		p, err := upinpfx.OpenPFX(filepath.Join(f.dir, name), password)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		for _, pair := range p.Pairs() {
			if pair.Cert == nil {
				continue // a key with no certificate
			}
			c, err := pair.TLSCertificate()
			if err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			names := pair.Cert.DNSNames
			if len(names) == 0 && pair.Cert.Subject.CommonName != "" {
				names = []string{pair.Cert.Subject.CommonName}
			}
			pc := pfxCert{cert: &c, leaf: pair.Cert}
			for _, n := range names {
				pc.names = append(pc.names, strings.ToLower(n))
			}
			out = append(out, pc)
		}
	}
	return out, nil
}

// certs returns the certificates as the folder has them now. A folder that cannot
// be read any more leaves those there were in use.
func (f *pfxFolder) certs() ([]pfxCert, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.read && time.Since(f.looked) < certLook {
		return f.have, nil
	}
	f.looked = time.Now()
	stamp, files, err := f.stampNow()
	if err == nil && (!f.read || stamp != f.stamp) {
		var have []pfxCert
		if have, err = f.load(files); err == nil {
			f.have, f.stamp, f.read = have, stamp, true
			return f.have, nil
		}
	}
	if err != nil {
		if !f.read {
			return nil, fmt.Errorf("certificates of %s: %w", f.dir, err)
		}
		fmt.Fprintf(os.Stderr, "certificates of %s: %v: those there were are still used\n", f.dir, err)
	}
	return f.have, nil
}

// covers tells how a name of a certificate is for a domain: 2 when it is that
// domain, 1 when it is every domain one part longer than what follows its "*.",
// 0 when it is not for it.
func covers(name, domain string) int {
	if name == domain {
		return 2
	}
	if rest, ok := strings.CutPrefix(name, "*."); ok {
		if _, after, ok := strings.Cut(domain, "."); ok && after == rest {
			return 1
		}
	}
	return 0
}

// get returns the certificate of the folder for a domain, nil when it has none.
// One that names the domain goes before one that is for all of its kind; one that
// is in its time, before one that is not; and of those left, the one that is good
// for longer.
func (f *pfxFolder) get(domain string) (*tls.Certificate, error) {
	have, err := f.certs()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	var (
		best  *pfxCert
		score int
	)
	for i := range have {
		c := &have[i]
		how := 0
		for _, n := range c.names {
			how = max(how, covers(n, domain))
		}
		if how == 0 {
			continue
		}
		s := how
		if !now.Before(c.leaf.NotBefore) && now.Before(c.leaf.NotAfter) {
			s += 10
		}
		if best == nil || s > score || (s == score && c.leaf.NotAfter.After(best.leaf.NotAfter)) {
			best, score = c, s
		}
	}
	if best == nil {
		return nil, nil
	}
	return best.cert, nil
}

var _ = json.Valid // strictJSON is the reader of certs.json
