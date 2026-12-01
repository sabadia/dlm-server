// Package webui serves the browser UI: a single-page app built from the dlm
// Flutter app for the web, either the copy embedded in the binary or a
// directory chosen with server.web_dir.
//
// Everything it serves is public static code; all data comes from /v1, which
// has its own authentication. It adds the security headers a page that talks
// to the API should have, and answers deep links such as /downloads/active
// with the app's index.html so the app's router can take over.
package webui

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
)

// dist holds the built UI when the build fetched one (tools/fetch_web.sh);
// it is not in git, only its .gitkeep is. placeholder is what a build without
// the UI serves instead.
//
//go:embed all:dist
var dist embed.FS

//go:embed placeholder
var placeholder embed.FS

// Bundled returns the web UI built into the binary: the real one when the
// build included it, else a placeholder page that says it is missing.
func Bundled() (fs.FS, error) {
	if sub, err := fs.Sub(dist, "dist"); err == nil {
		if _, err := fs.Stat(sub, "index.html"); err == nil {
			return sub, nil
		}
	}
	sub, err := fs.Sub(placeholder, "placeholder")
	if err != nil {
		return nil, errors.New("webui: the embedded UI is missing")
	}
	return sub, nil
}

// Largest file the handler reads into memory.
const maxFileBytes = 64 << 20

// Smallest file worth compressing.
const minGzipBytes = 1 << 10

// csp is the Content-Security-Policy of every page. The app is a Flutter web
// build: it needs WebAssembly, inline styles and blob workers, and talks only
// to its own origin.
const csp = "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; worker-src 'self' blob:; " +
	"object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'"

// Handler serves a built web UI from a file system.
type Handler struct {
	root  fs.FS
	log   *slog.Logger
	cache bool

	mu      sync.Mutex
	entries map[string]*entry
}

type entry struct {
	body []byte
	gz   []byte // nil when not worth compressing
	etag string
	ctyp string
}

// Options configure New.
type Options struct {
	// Logger receives read errors. Nil discards them.
	Logger *slog.Logger
	// NoCache re-reads files on every request, for a UI directory that is
	// being rebuilt. The embedded UI never changes and is cached.
	NoCache bool
}

// New returns a Handler for the UI in root.
func New(root fs.FS, opts Options) *Handler {
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Handler{root: root, log: log, cache: !opts.NoCache, entries: map[string]*entry{}}
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	setSecurityHeaders(w)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name, ok := cleanName(r.URL.Path)
	if !ok {
		http.NotFound(w, r)
		return
	}
	e := h.load(name)
	if e == nil && path.Ext(name) == "" {
		// A route of the app, not a file: the app's own router takes it from here.
		e = h.load("index.html")
	}
	if e == nil {
		http.NotFound(w, r)
		return
	}
	h.write(w, r, e)
}

// cleanName turns a URL path into a file name inside the UI, or reports that
// it names nothing a visitor may have (hidden files, odd paths).
func cleanName(urlPath string) (string, bool) {
	name := strings.TrimPrefix(path.Clean("/"+urlPath), "/")
	if name == "" {
		return "index.html", true
	}
	if !fs.ValidPath(name) {
		return "", false
	}
	for seg := range strings.SplitSeq(name, "/") {
		if strings.HasPrefix(seg, ".") {
			return "", false
		}
	}
	return name, true
}

// load reads a file, or returns nil when there is no such regular file.
func (h *Handler) load(name string) *entry {
	if h.cache {
		h.mu.Lock()
		e, ok := h.entries[name]
		h.mu.Unlock()
		if ok {
			return e
		}
	}
	e := h.read(name)
	// Only what exists is kept: a request for a name that does not would
	// otherwise add one entry per made-up path, without limit.
	if h.cache && e != nil {
		h.mu.Lock()
		h.entries[name] = e
		h.mu.Unlock()
	}
	return e
}

func (h *Handler) read(name string) *entry {
	f, err := h.root.Open(name)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			h.log.Warn("web UI: open a file", "file", name, "error", err)
		}
		return nil
	}
	defer f.Close() //nolint:errcheck // read-only file
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil || len(body) > maxFileBytes {
		h.log.Warn("web UI: read a file", "file", name, "error", err)
		return nil
	}
	sum := sha256.Sum256(body)
	e := &entry{body: body, etag: `"` + hex.EncodeToString(sum[:12]) + `"`, ctyp: contentType(name)}
	if compressible(e.ctyp) && len(body) >= minGzipBytes {
		var buf bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression) //nolint:errcheck // the level is valid
		if _, err := zw.Write(body); err == nil && zw.Close() == nil && buf.Len() < len(body) {
			e.gz = buf.Bytes()
		}
	}
	return e
}

func (h *Handler) write(w http.ResponseWriter, r *http.Request, e *entry) {
	hd := w.Header()
	hd.Set("Content-Type", e.ctyp)
	hd.Set("ETag", e.etag)
	// The app is a handful of files that change with every release: let the
	// browser keep them but always ask first.
	hd.Set("Cache-Control", "no-cache")
	hd.Add("Vary", "Accept-Encoding")
	if matches(r.Header.Get("If-None-Match"), e.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	body := e.body
	if e.gz != nil && acceptsGzip(r.Header.Get("Accept-Encoding")) {
		hd.Set("Content-Encoding", "gzip")
		body = e.gz
	}
	hd.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body) //nolint:errcheck,gosec // static files of the UI with their own content type, nosniff and a CSP; the client may have gone away
	}
}

func setSecurityHeaders(w http.ResponseWriter) {
	hd := w.Header()
	hd.Set("Content-Security-Policy", csp)
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("X-Frame-Options", "DENY")
	hd.Set("Referrer-Policy", "same-origin")
	hd.Set("Cross-Origin-Opener-Policy", "same-origin")
	hd.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=()")
}

const disabledPage = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>dlm</title>
<style>
body{font:16px/1.5 system-ui,sans-serif;max-width:36rem;margin:4rem auto;padding:0 1rem;color:#1b1b1f}
code{background:#eef;padding:.1em .3em;border-radius:4px}
@media (prefers-color-scheme:dark){body{background:#111114;color:#e6e6ea}code{background:#26263a}}
</style></head>
<body>
<h1>dlm web UI is off for this connection</h1>
<p>This daemon serves its web UI to other machines only after a username and password are set.
On the machine dlm runs on, run:</p>
<p><code>dlm web password set</code></p>
<p>then reload this page. API clients with a token are not affected.</p>
</body></html>
`

// Disabled answers a request from another machine while no web password is
// set: a short page that says what to do, with no part of the app.
func Disabled(w http.ResponseWriter, r *http.Request) {
	setSecurityHeaders(w)
	hd := w.Header()
	hd.Set("Content-Type", "text/html; charset=utf-8")
	hd.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusForbidden)
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, disabledPage) //nolint:errcheck // the client went away
	}
}

func contentType(name string) string {
	switch path.Ext(name) {
	case ".wasm":
		return "application/wasm"
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".json", ".map":
		return "application/json; charset=utf-8"
	case ".html":
		return "text/html; charset=utf-8"
	case ".webmanifest":
		return "application/manifest+json"
	}
	if t := mime.TypeByExtension(path.Ext(name)); t != "" {
		return t
	}
	return "application/octet-stream"
}

func compressible(ctype string) bool {
	switch {
	case strings.HasPrefix(ctype, "text/"), strings.HasPrefix(ctype, "application/json"),
		strings.HasPrefix(ctype, "application/wasm"), strings.HasPrefix(ctype, "application/manifest+json"),
		strings.HasPrefix(ctype, "image/svg+xml"):
		return true
	}
	return false
}

func acceptsGzip(header string) bool {
	for part := range strings.SplitSeq(header, ",") {
		coding, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(coding), "gzip") {
			continue
		}
		q := 1.0
		for p := range strings.SplitSeq(params, ";") {
			if k, v, ok := strings.Cut(strings.TrimSpace(p), "="); ok && strings.EqualFold(strings.TrimSpace(k), "q") {
				if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
					q = f
				}
			}
		}
		return q > 0
	}
	return false
}

// matches reports whether an If-None-Match header names etag.
func matches(header, etag string) bool {
	for part := range strings.SplitSeq(header, ",") {
		if p := strings.TrimSpace(part); p == etag || p == "*" || p == "W/"+etag {
			return true
		}
	}
	return false
}
