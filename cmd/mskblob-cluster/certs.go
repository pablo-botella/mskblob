package main

import (
	"crypto/tls"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// certLook is how long a certificate is used before its files are looked at again
// for a change.
const certLook = 10 * time.Second

// pemPair is a certificate and its key, in two PEM files that something else
// writes: when either changes, it is read again.
type pemPair struct {
	cert, key string

	mu     sync.Mutex
	have   *tls.Certificate
	stamp  string // of the files have was read from
	looked time.Time
}

// stamp tells one writing of the files from the next.
func (p *pemPair) stampNow() (string, error) {
	var b strings.Builder
	for _, f := range []string{p.cert, p.key} {
		fi, err := os.Stat(f)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "%d %d;", fi.Size(), fi.ModTime().UnixNano())
	}
	return b.String(), nil
}

// get returns the certificate as its files have it now. One that cannot be read
// any more — a renewal half written — leaves the one there was in use.
func (p *pemPair) get() (*tls.Certificate, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.have != nil && time.Since(p.looked) < certLook {
		return p.have, nil
	}
	p.looked = time.Now()
	stamp, err := p.stampNow()
	if err == nil && (p.have == nil || stamp != p.stamp) {
		var c tls.Certificate
		if c, err = tls.LoadX509KeyPair(p.cert, p.key); err == nil {
			p.have, p.stamp = &c, stamp
			return p.have, nil
		}
	}
	if err != nil {
		if p.have == nil {
			return nil, fmt.Errorf("certificate %s: %w", p.cert, err)
		}
		fmt.Fprintf(os.Stderr, "certificate %s: %v: the one there was is still used\n", p.cert, err)
	}
	return p.have, nil
}

// certs is the certificates of a cluster: one for each domain that has its own,
// and the one for every other.
type certs struct {
	byDomain map[string]*pemPair
	folder   *pfxFolder // the "certs" of the cluster; nil = none
	other    *pemPair   // of the host "*", or else the "tls" of the cluster; nil = none
}

// openCerts reads the certificates the cluster names, all of them now, so that
// one that cannot be read is told when the server starts. It is nil when the
// cluster names none, and it is served over plain HTTP.
func (g *cluster) openCerts() (*certs, error) {
	c := &certs{byDomain: map[string]*pemPair{}}
	if g.TLS != nil {
		c.other = &pemPair{cert: g.TLS.Cert, key: g.TLS.Key}
	}
	for domain, h := range g.Hosts {
		if h.Cert == "" {
			continue
		}
		p := &pemPair{cert: h.Cert, key: h.Key}
		if domain == "*" {
			c.other = p
			continue
		}
		c.byDomain[domain] = p
	}
	if g.Certs != "" {
		c.folder = &pfxFolder{dir: g.Certs}
		if _, err := c.folder.certs(); err != nil {
			return nil, err
		}
	}
	if c.other == nil && len(c.byDomain) == 0 && c.folder == nil {
		return nil, nil
	}
	if c.other != nil {
		if _, err := c.other.get(); err != nil {
			return nil, err
		}
	}
	for domain, p := range c.byDomain {
		if _, err := p.get(); err != nil {
			return nil, fmt.Errorf("host %q: %w", domain, err)
		}
	}
	return c, nil
}

// get returns the certificate a connection for a domain is answered with.
func (c *certs) get(domain string) (*tls.Certificate, error) {
	domain = strings.ToLower(strings.TrimSuffix(domain, "."))
	if p := c.byDomain[domain]; p != nil {
		return p.get()
	}
	if c.folder != nil {
		if cert, err := c.folder.get(domain); err != nil || cert != nil {
			return cert, err
		}
	}
	if c.other != nil {
		return c.other.get()
	}
	return nil, fmt.Errorf("no certificate for %q", domain)

}
