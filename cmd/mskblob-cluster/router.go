package main

import (
	"fmt"
	"net/http"
	"net/http/httputil"
	"os"
	"strings"
)

// proxy hands the requests under a path of a domain to another server, with what
// the path begins with changed for what it begins with there. Nothing else of the
// request is changed: its method, its query, its headers and its body go as they
// came.
type proxy struct {
	rp      *httputil.ReverseProxy
	methods map[string]bool // nil = all of them
	allow   string
}

func newProxy(domain, prefix string, t target) *proxy {
	p := &proxy{}
	if len(t.Methods) > 0 {
		p.methods = map[string]bool{}
		for _, m := range t.Methods {
			p.methods[m] = true
		}
		p.allow = strings.Join(t.Methods, ", ")
	}
	p.rp = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			// What follows the path of the domain, after what the other server
			// has in its place.
			rest := pr.In.URL.Path
			if prefix != "/" {
				rest = strings.TrimPrefix(rest, prefix)
			}
			pr.Out.URL.Path, pr.Out.URL.RawPath = rest, ""
			pr.SetURL(t.url)
			if rest == "" { // the path itself: what the other server has in its place, as it is
				if pr.Out.URL.Path, pr.Out.URL.RawPath = t.url.Path, ""; t.url.Path == "" {
					pr.Out.URL.Path = "/"
				}
			}

			// Who asked, and for what domain and how: said anew here, and not
			// as whoever asked may have said it of itself.
			pr.SetXForwarded()
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			fmt.Fprintf(os.Stderr, "%s%s: %s: %v\n", domain, prefix, t.To, err)
			http.Error(w, http.StatusText(http.StatusBadGateway), http.StatusBadGateway)
		},
	}
	return p
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if p.methods != nil && !p.methods[r.Method] {
		w.Header().Set("Allow", p.allow)
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	p.rp.ServeHTTP(w, r)
}
