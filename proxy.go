// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package ntbrainbox

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
)

// Upstream is one service a confined worker may reach through the proxy.
type Upstream struct {
	// URL is where requests are sent, for example
	// "https://api.example.com/v1". The worker's request path is appended.
	URL string
	// Headers are set on every forwarded request, replacing whatever the
	// worker sent under those names. This is where an API key goes: the
	// host adds it here, and it never enters the sandbox.
	Headers map[string]string
	// AllowedPaths, when non-empty, restricts the worker's request path to
	// these exact paths (e.g. "/chat/completions") or prefixes ending in "/"
	// (e.g. "/models/"). Requests for any other path, or paths that are not
	// clean, are refused with 403 Forbidden.
	AllowedPaths []string
}

// ProxyStats counts what a proxy has done.
type ProxyStats struct {
	Forwarded int64 // requests sent on to an upstream
	Refused   int64 // requests naming no configured upstream
}

type upstreamEntry struct {
	proxy        *httputil.ReverseProxy
	allowedPaths []string
}

// Proxy is the host end of a worker's only way out: an HTTP server on a Unix
// socket that forwards to a fixed set of upstreams and to nothing else. The
// allowlist is the set of upstream names; there is no way for a worker to
// name another destination.
type Proxy struct {
	path      string
	dir       string // created by ServeProxy and removed on Close, or empty
	ln        net.Listener
	srv       *http.Server
	upstreams map[string]upstreamEntry
	forwarded atomic.Int64
	refused   atomic.Int64
	closeOnce sync.Once
}

// workerHeaders are never forwarded as the worker sent them: a worker has no
// credentials or provider beta gates of its own to present, and must not be
// able to supply some.
var workerHeaders = []string{
	"Authorization", "Proxy-Authorization", "Cookie",
	"X-Api-Key", "Api-Key", "X-Goog-Api-Key", "X-Goog-User-Project",
	"Anthropic-Beta",
}

// workerQueryParams are stripped (case-insensitively) from a worker's query
// string so credentials or beta flags cannot be smuggled in the URL.
var workerQueryParams = map[string]bool{
	"key": true, "api_key": true, "apikey": true,
	"access_token": true, "token": true, "beta": true,
}

// ServeProxy starts a proxy on a new Unix socket and returns it. Pass its
// Path as BoxOptions.ProxySocket. A worker selects an upstream by the host
// name in its request URL: a request for "http://models/chat" goes to the
// upstream named "models". Requests for any other name are refused.
//
// The socket is created in a fresh directory readable only by this user,
// with a path short enough for a socket address. Close removes it.
func ServeProxy(upstreams map[string]Upstream) (*Proxy, error) {
	p := &Proxy{upstreams: make(map[string]upstreamEntry, len(upstreams))}
	for name, up := range upstreams {
		if name == "" || strings.ContainsAny(name, "/:@ ") || name != strings.ToLower(name) {
			return nil, fmt.Errorf("ntbrainbox: upstream name %q must be a lower-case host name with no port", name)
		}
		target, err := url.Parse(up.URL)
		if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" {
			return nil, fmt.Errorf("ntbrainbox: upstream %q: %q is not an http or https URL", name, up.URL)
		}
		for _, ap := range up.AllowedPaths {
			if !strings.HasPrefix(ap, "/") {
				return nil, fmt.Errorf("ntbrainbox: upstream %q: allowed path %q must start with \"/\"", name, ap)
			}
		}
		p.upstreams[name] = upstreamEntry{
			proxy:        newUpstreamProxy(target, up.Headers),
			allowedPaths: append([]string(nil), up.AllowedPaths...),
		}
	}

	// A socket address holds about a hundred bytes, and the usual temporary
	// directory on macOS is longer than that, so the socket goes in /tmp.
	dir, err := os.MkdirTemp("/tmp", "ntb-")
	if err != nil {
		return nil, fmt.Errorf("ntbrainbox: proxy socket directory: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	p.dir, p.path = dir, filepath.Join(dir, "proxy.sock")
	ln, err := net.Listen("unix", p.path)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("ntbrainbox: proxy socket: %w", err)
	}
	if err := os.Chmod(p.path, 0o600); err != nil {
		_ = ln.Close()
		_ = os.RemoveAll(dir)
		return nil, err
	}
	p.ln = ln
	p.srv = &http.Server{Handler: http.HandlerFunc(p.serve)}
	go func() { _ = p.srv.Serve(ln) }()
	return p, nil
}

func newUpstreamProxy(target *url.URL, headers map[string]string) *httputil.ReverseProxy {
	targetQuery := target.Query()
	return &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Host = target.Host
			if r.Out.URL.RawQuery != "" || len(targetQuery) > 0 {
				q := r.In.URL.Query()
				for k := range q {
					if workerQueryParams[strings.ToLower(k)] {
						q.Del(k)
					}
				}
				for k, vs := range targetQuery {
					q[k] = append([]string(nil), vs...)
				}
				r.Out.URL.RawQuery = q.Encode()
			}
			for _, h := range workerHeaders {
				r.Out.Header.Del(h)
			}
			for k, v := range headers {
				r.Out.Header.Set(k, v)
			}
		},
		// Model responses stream; pass each chunk on as it arrives.
		FlushInterval: -1,
	}
}

func pathAllowed(reqPath string, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	if reqPath == "" || !strings.HasPrefix(reqPath, "/") {
		return false
	}
	// Reject dot-segments ("/v1/chat/../files") before matching.
	cleaned := path.Clean(reqPath)
	if strings.HasSuffix(reqPath, "/") && cleaned != "/" {
		cleaned += "/"
	}
	if cleaned != reqPath {
		return false
	}
	for _, a := range allowed {
		if reqPath == a || (strings.HasSuffix(a, "/") && strings.HasPrefix(reqPath, a)) {
			return true
		}
	}
	return false
}

func (p *Proxy) serve(w http.ResponseWriter, r *http.Request) {
	name := strings.ToLower(r.Host)
	if host, _, err := net.SplitHostPort(name); err == nil {
		name = host
	}
	up, ok := p.upstreams[name]
	if !ok || r.Method == http.MethodConnect || !pathAllowed(r.URL.Path, up.allowedPaths) {
		p.refused.Add(1)
		http.Error(w, "this destination is not allowed", http.StatusForbidden)
		return
	}
	p.forwarded.Add(1)
	up.proxy.ServeHTTP(w, r)
}

// Path is the proxy's socket, for BoxOptions.ProxySocket.
func (p *Proxy) Path() string { return p.path }

// Stats reports how many requests were forwarded and how many refused.
func (p *Proxy) Stats() ProxyStats {
	return ProxyStats{Forwarded: p.forwarded.Load(), Refused: p.refused.Load()}
}

// Close stops the proxy and removes its socket.
func (p *Proxy) Close() error {
	var err error
	p.closeOnce.Do(func() {
		err = p.srv.Close()
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		if p.dir != "" {
			_ = os.RemoveAll(p.dir)
		}
	})
	return err
}
