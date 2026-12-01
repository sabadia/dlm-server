package api

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sabadia/dlm-server/internal/config"
)

func uiFS() fstest.MapFS {
	return fstest.MapFS{
		"index.html":   {Data: []byte("<html>the app</html>")},
		"main.dart.js": {Data: []byte("app code")},
	}
}

func newUIFixture(t *testing.T, password bool) *webFixture {
	t.Helper()
	f := newWebFixture(t, password)
	ui, err := newWebUI(f.cfg, uiFS(), nil)
	if err != nil {
		t.Fatal(err)
	}
	// Rebuild the handler chain with the UI in place.
	f.s.ui = ui
	h, err := f.s.buildHandler()
	if err != nil {
		t.Fatal(err)
	}
	f.s.handler = h
	return f
}

func TestWebUIIsServedToThisMachineWithoutAPassword(t *testing.T) {
	f := newUIFixture(t, false)
	for _, path := range []string{"/", "/index.html", "/downloads/active", "/settings/general"} {
		w := f.do(t, wreq{method: http.MethodGet, path: path})
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "the app") {
			t.Errorf("GET %s: status %d, body %q", path, w.Code, w.Body)
		}
		if !strings.Contains(w.Header().Get("Content-Security-Policy"), "default-src 'self'") {
			t.Errorf("GET %s: no CSP", path)
		}
	}
	if w := f.do(t, wreq{method: http.MethodGet, path: "/main.dart.js"}); w.Code != http.StatusOK || w.Body.String() != "app code" {
		t.Errorf("asset: status %d body %q", w.Code, w.Body)
	}
	if w := f.do(t, wreq{method: http.MethodGet, path: "/nope.js"}); w.Code != http.StatusNotFound {
		t.Errorf("missing file: status %d", w.Code)
	}
}

// Until a password is set, another machine gets no part of the app, but its
// API access with a token is untouched.
func TestWebUIIsWithheldFromOtherMachinesUntilAPasswordIsSet(t *testing.T) {
	f := newUIFixture(t, false)
	remote := wreq{remote: webRemoteAddr, host: "nas.local:17171"}
	for _, path := range []string{"/", "/downloads/active", "/main.dart.js", "/anything"} {
		q := remote
		q.method, q.path = http.MethodGet, path
		w := f.do(t, q)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "dlm web password set") || strings.Contains(w.Body.String(), "the app") {
			t.Errorf("GET %s from another machine: status %d, body %q", path, w.Code, w.Body)
		}
	}
	// A relayed request that looks local gets the same.
	if w := f.do(t, wreq{method: http.MethodGet, path: "/", headers: map[string]string{"X-Forwarded-For": "8.8.8.8"}}); w.Code != http.StatusForbidden {
		t.Errorf("relayed request: status %d, want 403", w.Code)
	}
	// The API with a token works from the same machine and place.
	q := remote
	q.method, q.path, q.token = http.MethodGet, "/v1/auth/whoami", testToken
	f.json(t, q, http.StatusOK, nil)
	q.path, q.token = "/v1/health", ""
	f.json(t, q, http.StatusOK, nil)
}

func TestWebUIIsServedToOtherMachinesOnceAPasswordIsSet(t *testing.T) {
	f := newUIFixture(t, true)
	w := f.do(t, wreq{method: http.MethodGet, path: "/", remote: webRemoteAddr, host: "nas.local:17171"})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "the app") {
		t.Errorf("status %d, body %q", w.Code, w.Body)
	}
	// The data stays behind the sign-in.
	assertProblem(t, f.do(t, wreq{method: http.MethodGet, path: "/v1/tasks", remote: webRemoteAddr, host: "nas.local:17171"}), http.StatusUnauthorized)
}

// The UI must never answer for an API path: an unknown /v1 path stays an API
// error (401 without a token, 404 with one), never the app's index.
func TestWebUIDoesNotShadowTheAPI(t *testing.T) {
	f := newUIFixture(t, false)
	assertProblem(t, f.do(t, wreq{method: http.MethodGet, path: "/v1/no-such-thing"}), http.StatusUnauthorized)
	w := f.do(t, wreq{method: http.MethodGet, path: "/v1/no-such-thing", token: testToken})
	if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "the app") {
		t.Errorf("unknown API path with a token: status %d body %q", w.Code, w.Body)
	}
	for _, path := range []string{"/openapi.json", "/openapi.yaml", "/openapi-3.0.json", "/docs"} {
		w := f.do(t, wreq{method: http.MethodGet, path: path})
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "the app") {
			t.Errorf("GET %s: status %d, served the app or failed", path, w.Code)
		}
	}
	// The same from another machine with no password: API paths are not gated by the UI rule.
	if w := f.do(t, wreq{method: http.MethodGet, path: "/openapi.json", remote: webRemoteAddr, host: "nas.local"}); w.Code != http.StatusOK {
		t.Errorf("openapi from another machine: status %d", w.Code)
	}
	// And a POST to the UI is not routed to the API either.
	if w := f.do(t, wreq{method: http.MethodPost, path: "/", body: `{}`}); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /: status %d, want 405", w.Code)
	}
}

func TestWebUIOff(t *testing.T) {
	f := newWebFixture(t, false, func(c *config.Config) { c.Server.WebUI = false })
	if f.s.ui != nil {
		t.Fatal("a UI handler exists although server.web_ui is false")
	}
	if w := f.do(t, wreq{method: http.MethodGet, path: "/"}); w.Code != http.StatusNotFound {
		t.Errorf("GET / with the UI off: status %d, want 404", w.Code)
	}
	f.json(t, wreq{method: http.MethodGet, path: "/v1/auth/whoami", token: testToken}, http.StatusOK, nil)
}

func TestWebDirOverridesTheBundledUI(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>from the directory</html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newWebFixture(t, false, func(c *config.Config) { c.Server.WebDir = dir })
	if w := f.do(t, wreq{method: http.MethodGet, path: "/"}); !strings.Contains(w.Body.String(), "from the directory") {
		t.Errorf("body %q", w.Body)
	}
	// A rebuilt UI shows without a restart.
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>rebuilt</html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if w := f.do(t, wreq{method: http.MethodGet, path: "/"}); !strings.Contains(w.Body.String(), "rebuilt") {
		t.Errorf("after a rebuild: body %q", w.Body)
	}

	// A directory that is not there is an error at start, not a blank page later.
	cfg := config.Default()
	cfg.Server.WebDir = filepath.Join(dir, "missing")
	if _, err := New(&cfg, Deps{Token: testToken}); err == nil || !strings.Contains(err.Error(), "server.web_dir") {
		t.Errorf("a missing web_dir: err = %v", err)
	}
}

func TestBundledPlaceholderIsServedByDefault(t *testing.T) {
	f := newWebFixture(t, false)
	if w := f.do(t, wreq{method: http.MethodGet, path: "/"}); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "does not include the web UI") {
		t.Errorf("status %d, body %q", w.Code, w.Body)
	}
}
