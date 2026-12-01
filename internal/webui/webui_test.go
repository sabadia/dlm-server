package webui

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func testUI() fstest.MapFS {
	return fstest.MapFS{
		"index.html":               {Data: []byte("<html>app</html>")},
		"main.dart.js":             {Data: []byte(strings.Repeat("console.log('dlm');\n", 500))},
		"canvaskit/canvaskit.wasm": {Data: []byte("\x00asm\x01\x00\x00\x00" + strings.Repeat("x", 2000))},
		"assets/logo.png":          {Data: []byte("\x89PNG not really")},
		"manifest.json":            {Data: []byte(`{"name":"dlm"}`)},
		".env":                     {Data: []byte("SECRET=1")},
		"assets/.hidden/x.txt":     {Data: []byte("hidden")},
	}
}

func get(t *testing.T, h http.Handler, method, target string, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, target, nil)
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestServesFilesAndRoutes(t *testing.T) {
	h := New(testUI(), Options{})
	for _, tc := range []struct {
		path   string
		status int
		ctype  string
		body   string
	}{
		{"/", 200, "text/html; charset=utf-8", "<html>app</html>"},
		{"/index.html", 200, "text/html; charset=utf-8", "<html>app</html>"},
		{"/main.dart.js", 200, "text/javascript; charset=utf-8", "console.log"},
		{"/canvaskit/canvaskit.wasm", 200, "application/wasm", "asm"},
		{"/assets/logo.png", 200, "image/png", "PNG"},
		{"/manifest.json", 200, "application/json; charset=utf-8", "dlm"},
		// A route of the app: the app's index, with 200 so a reload works.
		{"/downloads/active", 200, "text/html; charset=utf-8", "<html>app</html>"},
		{"/settings/general", 200, "text/html; charset=utf-8", "<html>app</html>"},
		// A file that is not there is a 404, not the app.
		{"/missing.js", 404, "", ""},
		{"/assets/missing.png", 404, "", ""},
		// Hidden files and traversal never reach the file system.
		{"/.env", 404, "", ""},
		{"/assets/.hidden/x.txt", 404, "", ""},
		{"/../.env", 404, "", ""},
		{"/%2e%2e/.env", 404, "", ""},
		{"/..%2f..%2fetc/passwd", 200, "text/html; charset=utf-8", "<html>app</html>"}, // one odd route name; no file escapes
	} {
		w := get(t, h, http.MethodGet, tc.path)
		if w.Code != tc.status {
			t.Errorf("GET %s: status %d, want %d", tc.path, w.Code, tc.status)
			continue
		}
		if tc.ctype != "" && w.Header().Get("Content-Type") != tc.ctype {
			t.Errorf("GET %s: Content-Type %q, want %q", tc.path, w.Header().Get("Content-Type"), tc.ctype)
		}
		if tc.body != "" && !strings.Contains(w.Body.String(), tc.body) && w.Header().Get("Content-Encoding") == "" {
			t.Errorf("GET %s: body %q lacks %q", tc.path, w.Body.String(), tc.body)
		}
		if strings.Contains(w.Body.String(), "SECRET") || strings.Contains(w.Body.String(), "hidden") {
			t.Errorf("GET %s leaked a hidden file", tc.path)
		}
	}
}

func TestOnlyReadMethods(t *testing.T) {
	h := New(testUI(), Options{})
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		w := get(t, h, m, "/")
		if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, HEAD" {
			t.Errorf("%s /: status %d Allow %q", m, w.Code, w.Header().Get("Allow"))
		}
	}
	w := get(t, h, http.MethodHead, "/")
	if w.Code != 200 || w.Body.Len() != 0 || w.Header().Get("Content-Length") != "16" {
		t.Errorf("HEAD /: status %d, %d body bytes, Content-Length %q", w.Code, w.Body.Len(), w.Header().Get("Content-Length"))
	}
}

func TestSecurityHeadersOnEveryResponse(t *testing.T) {
	h := New(testUI(), Options{})
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/"}, {http.MethodGet, "/missing.js"}, {http.MethodPost, "/"}, {http.MethodGet, "/.env"},
	} {
		w := get(t, h, tc.method, tc.path)
		hd := w.Header()
		for k, want := range map[string]string{
			"X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY", "Referrer-Policy": "same-origin",
		} {
			if hd.Get(k) != want {
				t.Errorf("%s %s: %s = %q, want %q", tc.method, tc.path, k, hd.Get(k), want)
			}
		}
		policy := hd.Get("Content-Security-Policy")
		for _, must := range []string{"default-src 'self'", "frame-ancestors 'none'", "object-src 'none'", "connect-src 'self'", "'wasm-unsafe-eval'"} {
			if !strings.Contains(policy, must) {
				t.Errorf("%s %s: CSP %q lacks %q", tc.method, tc.path, policy, must)
			}
		}
		if strings.Contains(policy, "unsafe-eval'") && !strings.Contains(policy, "wasm-unsafe-eval") {
			t.Errorf("CSP allows eval: %q", policy)
		}
	}
}

func TestETagAndNotModified(t *testing.T) {
	h := New(testUI(), Options{})
	first := get(t, h, http.MethodGet, "/main.dart.js")
	etag := first.Header().Get("ETag")
	if etag == "" || first.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("ETag %q, Cache-Control %q", etag, first.Header().Get("Cache-Control"))
	}
	for _, inm := range []string{etag, "W/" + etag, `"other", ` + etag, "*"} {
		w := get(t, h, http.MethodGet, "/main.dart.js", "If-None-Match", inm)
		if w.Code != http.StatusNotModified || w.Body.Len() != 0 {
			t.Errorf("If-None-Match %q: status %d with %d body bytes", inm, w.Code, w.Body.Len())
		}
	}
	if w := get(t, h, http.MethodGet, "/main.dart.js", "If-None-Match", `"stale"`); w.Code != 200 {
		t.Errorf("a stale ETag: status %d, want 200", w.Code)
	}
	if other := get(t, h, http.MethodGet, "/manifest.json").Header().Get("ETag"); other == etag {
		t.Error("two different files share an ETag")
	}
}

func TestGzip(t *testing.T) {
	h := New(testUI(), Options{})
	plain := get(t, h, http.MethodGet, "/main.dart.js")
	if plain.Header().Get("Content-Encoding") != "" {
		t.Error("compressed without being asked")
	}
	zipped := get(t, h, http.MethodGet, "/main.dart.js", "Accept-Encoding", "br, gzip;q=0.8")
	if zipped.Header().Get("Content-Encoding") != "gzip" || zipped.Body.Len() >= plain.Body.Len() {
		t.Fatalf("Content-Encoding %q, %d vs %d bytes", zipped.Header().Get("Content-Encoding"), zipped.Body.Len(), plain.Body.Len())
	}
	if zipped.Header().Get("Vary") != "Accept-Encoding" || zipped.Header().Get("ETag") != plain.Header().Get("ETag") {
		t.Errorf("Vary %q, ETag %q vs %q", zipped.Header().Get("Vary"), zipped.Header().Get("ETag"), plain.Header().Get("ETag"))
	}
	zr, err := gzip.NewReader(bytes.NewReader(zipped.Body.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(zr)
	if err != nil || !bytes.Equal(got, plain.Body.Bytes()) {
		t.Errorf("gunzip differs from the plain body: %v", err)
	}
	if w := get(t, h, http.MethodGet, "/main.dart.js", "Accept-Encoding", "gzip;q=0"); w.Header().Get("Content-Encoding") != "" {
		t.Error("gzip;q=0 was taken as acceptance")
	}
	if w := get(t, h, http.MethodGet, "/assets/logo.png", "Accept-Encoding", "gzip"); w.Header().Get("Content-Encoding") != "" {
		t.Error("an image was compressed")
	}
	if w := get(t, h, http.MethodGet, "/manifest.json", "Accept-Encoding", "gzip"); w.Header().Get("Content-Encoding") != "" {
		t.Error("a tiny file was compressed")
	}
	if w := get(t, h, http.MethodGet, "/canvaskit/canvaskit.wasm", "Accept-Encoding", "gzip"); w.Header().Get("Content-Encoding") != "gzip" {
		t.Error("wasm was not compressed")
	}
}

func TestNoCacheRereadsFiles(t *testing.T) {
	ui := testUI()
	cached, fresh := New(ui, Options{}), New(ui, Options{NoCache: true})
	get(t, cached, http.MethodGet, "/")
	get(t, fresh, http.MethodGet, "/")
	ui["index.html"] = &fstest.MapFile{Data: []byte("<html>rebuilt</html>")}
	if !strings.Contains(get(t, cached, http.MethodGet, "/").Body.String(), "app") {
		t.Error("the cached handler re-read the file")
	}
	if !strings.Contains(get(t, fresh, http.MethodGet, "/").Body.String(), "rebuilt") {
		t.Error("the no-cache handler served the old file")
	}
	// A file added later is found too.
	ui["late.js"] = &fstest.MapFile{Data: []byte("1")}
	if w := get(t, fresh, http.MethodGet, "/late.js"); w.Code != 200 {
		t.Errorf("late file: status %d", w.Code)
	}
}

func TestAppWithoutIndexIs404(t *testing.T) {
	h := New(fstest.MapFS{"a.js": {Data: []byte("1")}}, Options{})
	if w := get(t, h, http.MethodGet, "/downloads"); w.Code != 404 {
		t.Errorf("status %d, want 404 when there is no index.html", w.Code)
	}
}

func TestDisabledPage(t *testing.T) {
	w := httptest.NewRecorder()
	Disabled(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusForbidden || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Frame-Options") != "DENY" {
		t.Errorf("status %d, Cache-Control %q", w.Code, w.Header().Get("Cache-Control"))
	}
	if body := w.Body.String(); !strings.Contains(body, "dlm web password set") || strings.Contains(body, "<script") {
		t.Errorf("body = %s", body)
	}
}

func TestBundledPlaceholder(t *testing.T) {
	root, err := Bundled()
	if err != nil {
		t.Fatal(err)
	}
	w := get(t, New(root, Options{}), http.MethodGet, "/")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "does not include the web UI") {
		t.Errorf("status %d, body %q", w.Code, w.Body.String())
	}
}

// A request for a name that does not exist must not add anything to the cache,
// or made-up paths would grow it without limit.
func TestMissesAreNotCached(t *testing.T) {
	h := New(testUI(), Options{})
	for i := range 500 {
		get(t, h, http.MethodGet, fmt.Sprintf("/made-up-%d.js", i))
	}
	h.mu.Lock()
	n := len(h.entries)
	h.mu.Unlock()
	if n != 0 {
		t.Errorf("%d cache entries after 500 misses, want 0", n)
	}
	get(t, h, http.MethodGet, "/")
	h.mu.Lock()
	n = len(h.entries)
	h.mu.Unlock()
	if n != 1 {
		t.Errorf("%d cache entries after one hit, want 1", n)
	}
}
