package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sabadia/dlm-server/internal/auth"
	"github.com/sabadia/dlm-server/internal/config"
	"github.com/sabadia/dlm-server/internal/storage/sqlite"
	"github.com/sabadia/dlm-server/internal/webauth"
)

const (
	webLocalAddr  = "127.0.0.1:50000"
	webRemoteAddr = "192.168.1.20:50000"
	webTestPass   = "a good web password"
)

var webTestHash = sync.OnceValue(func() string {
	h, err := webauth.Hash(webTestPass)
	if err != nil {
		panic(err)
	}
	return h
})

type webFixture struct {
	s     *Server
	cfg   *config.Config
	clock *time.Time
}

// newWebFixture builds a server with sessions over a real config file; with
// password the web sign-in is set to admin / webTestPass.
func newWebFixture(t *testing.T, password bool, mutate ...func(*config.Config)) *webFixture {
	t.Helper()
	home := t.TempDir()
	cfg, err := config.Load(config.LoadOptions{Environ: func() []string { return []string{"DLM_HOME=" + home} }})
	if err != nil {
		t.Fatal(err)
	}
	if password {
		cfg.Server.WebAuth = config.WebAuthConfig{Username: "admin", PasswordHash: webTestHash()}
	}
	for _, m := range mutate {
		m(cfg)
	}
	store, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "dlm.db"), sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	sessions := auth.NewSessions(store.Sessions())
	if err := sessions.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	s, err := New(cfg, Deps{Token: testToken, Version: testVersion, Sessions: sessions, Tokens: auth.NewRegistry(store.Tokens())})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	s.login.clock = func() time.Time { return now }
	return &webFixture{s: s, cfg: cfg, clock: &now}
}

type wreq struct {
	method, path, body string
	remote, host       string // default: this machine
	token              string
	cookie             string
	headers            map[string]string
}

func (f *webFixture) do(t *testing.T, q wreq) *httptest.ResponseRecorder {
	t.Helper()
	var body io.Reader
	if q.body != "" {
		body = strings.NewReader(q.body)
	}
	r := httptest.NewRequest(q.method, q.path, body)
	r.RemoteAddr, r.Host = webLocalAddr, "127.0.0.1:17171"
	if q.remote != "" {
		r.RemoteAddr = q.remote
	}
	if q.host != "" {
		r.Host = q.host
	}
	if q.body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if q.token != "" {
		r.Header.Set("Authorization", "Bearer "+q.token)
	}
	if q.cookie != "" {
		r.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: q.cookie})
	}
	for k, v := range q.headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(w, r)
	return w
}

func (f *webFixture) json(t *testing.T, q wreq, want int, out any) *httptest.ResponseRecorder {
	t.Helper()
	w := f.do(t, q)
	if w.Code != want {
		t.Fatalf("%s %s: status %d, want %d; body: %s", q.method, q.path, w.Code, want, w.Body)
	}
	if out != nil {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatalf("decode %s: %v", w.Body, err)
		}
	}
	return w
}

func sessionCookieOf(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == auth.SessionCookie {
			return c
		}
	}
	t.Fatalf("no %s cookie in %v", auth.SessionCookie, w.Header())
	return nil
}

// signIn signs in and returns the cookie secret.
func (f *webFixture) signIn(t *testing.T, q wreq) string {
	t.Helper()
	q.method, q.path = http.MethodPost, "/v1/auth/login"
	if q.body == "" {
		q.body = `{}`
	}
	return sessionCookieOf(t, f.json(t, q, http.StatusOK, nil)).Value
}

func (f *webFixture) state(t *testing.T, q wreq) SessionInfo {
	t.Helper()
	q.method, q.path = http.MethodGet, "/v1/auth/session"
	var out SessionInfo
	f.json(t, q, http.StatusOK, &out)
	return out
}

func TestIsTrulyLocal(t *testing.T) {
	for name, tc := range map[string]struct {
		remote, host string
		headers      map[string]string
		want         bool
	}{
		"loopback and ip host":                   {"127.0.0.1:1", "127.0.0.1:17171", nil, true},
		"loopback and localhost":                 {"127.0.0.1:1", "localhost:17171", nil, true},
		"localhost any case":                     {"127.0.0.1:1", "LocalHost", nil, true},
		"ipv6 loopback":                          {"[::1]:1", "[::1]:17171", nil, true},
		"remote address":                         {"192.168.1.5:1", "127.0.0.1:17171", nil, false},
		"dns rebinding host":                     {"127.0.0.1:1", "evil.example.com:17171", nil, false},
		"lan name on loopback":                   {"127.0.0.1:1", "nas.local:17171", nil, false},
		"a host that only starts like localhost": {"127.0.0.1:1", "localhost.evil.com", nil, false},
		"relayed (x-forwarded-for)":              {"127.0.0.1:1", "127.0.0.1", map[string]string{"X-Forwarded-For": "8.8.8.8"}, false},
		"relayed (forwarded)":                    {"127.0.0.1:1", "127.0.0.1", map[string]string{"Forwarded": "for=8.8.8.8"}, false},
		"relayed (x-real-ip)":                    {"127.0.0.1:1", "127.0.0.1", map[string]string{"X-Real-IP": "8.8.8.8"}, false},
		"relayed (x-forwarded-host)":             {"127.0.0.1:1", "127.0.0.1", map[string]string{"X-Forwarded-Host": "nas.example.com"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr, r.Host = tc.remote, tc.host
			for k, v := range tc.headers {
				r.Header.Set(k, v)
			}
			if got := isTrulyLocal(r); got != tc.want {
				t.Errorf("isTrulyLocal = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSessionStateByWhoAndPassword(t *testing.T) {
	for name, tc := range map[string]struct {
		password bool
		remote   string
		want     SessionInfo
	}{
		"local, no password: walks in":   {false, "", SessionInfo{AutoLogin: true, WebEnabled: true, Local: true}},
		"remote, no password: no web UI": {false, webRemoteAddr, SessionInfo{}},
		"local, password: logs in":       {true, "", SessionInfo{PasswordSet: true, LoginRequired: true, WebEnabled: true, Local: true}},
		"remote, password: logs in":      {true, webRemoteAddr, SessionInfo{PasswordSet: true, LoginRequired: true, WebEnabled: true}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newWebFixture(t, tc.password)
			if got := f.state(t, wreq{remote: tc.remote}); got != tc.want {
				t.Errorf("state = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// What the feature must not break: a remote client with the bearer token works
// whether or not a web password is set.
func TestBearerTokenWorksRemotelyWithOrWithoutAPassword(t *testing.T) {
	for _, password := range []bool{false, true} {
		f := newWebFixture(t, password)
		var me WhoAmI
		f.json(t, wreq{method: http.MethodGet, path: "/v1/auth/whoami", remote: webRemoteAddr, host: "nas.local:17171", token: testToken}, http.StatusOK, &me)
		if me.Name != "primary" || me.Scope != auth.ScopeAdmin {
			t.Errorf("password=%v: whoami = %+v", password, me)
		}
		// And without it the API stays closed.
		w := f.do(t, wreq{method: http.MethodGet, path: "/v1/auth/whoami", remote: webRemoteAddr, host: "nas.local:17171"})
		assertProblem(t, w, http.StatusUnauthorized)
		if got := f.state(t, wreq{remote: webRemoteAddr, host: "nas.local:17171", token: testToken}); !got.Authenticated || got.Method != "token" {
			t.Errorf("password=%v: a token request is not reported as signed in: %+v", password, got)
		}
	}
}

func TestLoginWithoutAPasswordOnlyFromThisMachine(t *testing.T) {
	f := newWebFixture(t, false)
	w := f.json(t, wreq{method: http.MethodPost, path: "/v1/auth/login", body: `{}`}, http.StatusOK, nil)
	c := sessionCookieOf(t, w)
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Secure || c.Value == "" {
		t.Errorf("cookie = %+v, want HttpOnly, SameSite=Strict, Path=/ and no Secure without TLS", c)
	}

	var me WhoAmI
	f.json(t, wreq{method: http.MethodGet, path: "/v1/auth/whoami", cookie: c.Value}, http.StatusOK, &me)
	if me.Name != "web:local" || me.Scope != auth.ScopeAdmin {
		t.Errorf("whoami with the cookie = %+v", me)
	}
	if got := f.state(t, wreq{cookie: c.Value}); !got.Authenticated || got.Method != "session" || got.User != "local" || got.AutoLogin {
		t.Errorf("state with the cookie = %+v", got)
	}

	// From another machine, with no password set, it is refused.
	w = f.do(t, wreq{method: http.MethodPost, path: "/v1/auth/login", body: `{}`, remote: webRemoteAddr, host: "nas.local:17171"})
	assertProblem(t, w, http.StatusForbidden)
	if !strings.Contains(w.Body.String(), "auth.password_required") {
		t.Errorf("body = %s, want auth.password_required", w.Body)
	}
	// So is a relayed request that looks local.
	w = f.do(t, wreq{method: http.MethodPost, path: "/v1/auth/login", body: `{}`, headers: map[string]string{"X-Forwarded-For": "8.8.8.8"}})
	assertProblem(t, w, http.StatusForbidden)
	// And a DNS-rebinding page.
	w = f.do(t, wreq{method: http.MethodPost, path: "/v1/auth/login", body: `{}`, host: "evil.example.com"})
	assertProblem(t, w, http.StatusForbidden)
}

func TestCookieSecureOverTLS(t *testing.T) {
	f := newWebFixture(t, false, func(c *config.Config) { c.Server.TLSCert, c.Server.TLSKey = "c.pem", "k.pem" })
	if c := sessionCookieOf(t, f.json(t, wreq{method: http.MethodPost, path: "/v1/auth/login", body: `{}`}, http.StatusOK, nil)); !c.Secure {
		t.Errorf("cookie over TLS = %+v, want Secure", c)
	}
}

func TestLoginWithAPassword(t *testing.T) {
	f := newWebFixture(t, true)
	login := func(user, pass, remote string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(LoginBody{Username: user, Password: pass})
		return f.do(t, wreq{method: http.MethodPost, path: "/v1/auth/login", body: string(body), remote: remote, host: "nas.local:17171"})
	}
	for name, w := range map[string]*httptest.ResponseRecorder{
		"wrong password":   login("admin", "not the password", webRemoteAddr),
		"wrong username":   login("root", webTestPass, webRemoteAddr),
		"no credentials":   f.do(t, wreq{method: http.MethodPost, path: "/v1/auth/login", body: `{}`}),
		"username case":    login("Admin", webTestPass, webRemoteAddr),
		"password is user": login(webTestPass, "admin", webRemoteAddr),
	} {
		assertProblem(t, w, http.StatusUnauthorized)
		if !strings.Contains(w.Body.String(), "auth.invalid_credentials") {
			t.Errorf("%s: body = %s", name, w.Body)
		}
		if len(w.Result().Cookies()) != 0 {
			t.Errorf("%s: a refused sign-in set a cookie", name)
		}
	}
	w := login("admin", webTestPass, webRemoteAddr)
	if w.Code != http.StatusOK {
		t.Fatalf("right credentials: status %d, body %s", w.Code, w.Body)
	}
	var out LoginResult
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.User != "admin" || out.ExpiresAt.IsZero() {
		t.Errorf("result = %+v, %v", out, err)
	}
	cookie := sessionCookieOf(t, w).Value
	var me WhoAmI
	f.json(t, wreq{method: http.MethodGet, path: "/v1/auth/whoami", cookie: cookie, remote: webRemoteAddr, host: "nas.local:17171"}, http.StatusOK, &me)
	if me.Name != "web:admin" {
		t.Errorf("whoami = %+v", me)
	}
	// Without the cookie the API is closed to that browser.
	assertProblem(t, f.do(t, wreq{method: http.MethodGet, path: "/v1/auth/whoami", remote: webRemoteAddr, host: "nas.local:17171"}), http.StatusUnauthorized)
}

func TestLoginIsThrottledPerAddress(t *testing.T) {
	f := newWebFixture(t, true)
	bad := func(remote string) *httptest.ResponseRecorder {
		return f.do(t, wreq{method: http.MethodPost, path: "/v1/auth/login", body: `{"username":"admin","password":"wrong wrong"}`, remote: remote})
	}
	for i := range loginFreeAttempts {
		if w := bad(webRemoteAddr); w.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: status %d, want 401", i+1, w.Code)
		}
	}
	w := bad(webRemoteAddr)
	assertProblem(t, w, http.StatusTooManyRequests)
	if w.Header().Get("Retry-After") != "1" || !strings.Contains(w.Body.String(), "auth.too_many_attempts") {
		t.Errorf("Retry-After %q, body %s", w.Header().Get("Retry-After"), w.Body)
	}
	// Even the right password waits.
	right := wreq{method: http.MethodPost, path: "/v1/auth/login", body: `{"username":"admin","password":"` + webTestPass + `"}`, remote: webRemoteAddr}
	assertProblem(t, f.do(t, right), http.StatusTooManyRequests)
	// Another address is not slowed down.
	other := right
	other.remote = "192.168.1.99:40000"
	f.json(t, other, http.StatusOK, nil)

	// After the wait it may try again; the next wrong attempt waits twice as long.
	*f.clock = f.clock.Add(1100 * time.Millisecond)
	if w := bad(webRemoteAddr); w.Code != http.StatusUnauthorized {
		t.Fatalf("after the wait: status %d, want 401", w.Code)
	}
	w = bad(webRemoteAddr)
	assertProblem(t, w, http.StatusTooManyRequests)
	if w.Header().Get("Retry-After") != "2" {
		t.Errorf("Retry-After = %q, want 2 (doubled)", w.Header().Get("Retry-After"))
	}
	// A good sign-in clears it.
	*f.clock = f.clock.Add(3 * time.Second)
	f.json(t, right, http.StatusOK, nil)
	if w := bad(webRemoteAddr); w.Code != http.StatusUnauthorized {
		t.Errorf("after a good sign-in: status %d, want a fresh 401", w.Code)
	}
}

func TestThrottleWaitIsCapped(t *testing.T) {
	th := newLoginThrottle()
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	th.clock = func() time.Time { return now }
	for range 200 {
		th.fail("1.2.3.4")
	}
	if got := th.wait("1.2.3.4"); got != loginMaxWait {
		t.Errorf("wait after many failures = %v, want the cap %v", got, loginMaxWait)
	}
	now = now.Add(loginForget + loginMaxWait)
	th.fail("1.2.3.4")
	if got := th.wait("1.2.3.4"); got != 0 {
		t.Errorf("wait after a quiet hour and one failure = %v, want 0", got)
	}
}

func TestSetPasswordWithAToken(t *testing.T) {
	f := newWebFixture(t, false)
	put := func(body string) wreq {
		return wreq{method: http.MethodPut, path: "/v1/auth/password", body: body, token: testToken}
	}
	for name, body := range map[string]string{
		"short password": `{"username":"admin","newPassword":"short"}`,
		"blank password": `{"username":"admin","newPassword":"            "}`,
		"bad username":   `{"username":" admin","newPassword":"a long enough password"}`,
	} {
		assertProblem(t, f.do(t, put(body)), http.StatusUnprocessableEntity)
		if f.s.webCreds.Load() != nil {
			t.Fatalf("%s: a refused request set a password", name)
		}
	}
	// No token, no change.
	assertProblem(t, f.do(t, wreq{method: http.MethodPut, path: "/v1/auth/password", body: `{"username":"admin","newPassword":"a long enough password"}`}), http.StatusUnauthorized)

	early := f.signIn(t, wreq{}) // a session made while there was no password
	var out WebPasswordState
	f.json(t, put(`{"username":"admin","newPassword":"a long enough password"}`), http.StatusOK, &out)
	if !out.PasswordSet || out.Username != "admin" || out.SessionsRevoked != 1 {
		t.Errorf("state = %+v, want set, admin, 1 session ended", out)
	}
	// It applies at once.
	if got := f.state(t, wreq{remote: webRemoteAddr}); !got.PasswordSet || !got.LoginRequired {
		t.Errorf("state after = %+v", got)
	}
	assertProblem(t, f.do(t, wreq{method: http.MethodGet, path: "/v1/auth/whoami", cookie: early}), http.StatusUnauthorized)
	f.signIn(t, wreq{body: `{"username":"admin","password":"a long enough password"}`, remote: webRemoteAddr})

	// It is stored as a hash in the config file, which a restart reads.
	cfg, err := config.Load(config.LoadOptions{ConfigFile: f.cfg.File(), Environ: func() []string { return []string{"DLM_HOME=" + f.cfg.Home} }})
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Server.WebAuth.Set() || cfg.Server.WebAuth.Username != "admin" || !webauth.Verify(cfg.Server.WebAuth.PasswordHash, "a long enough password") ||
		strings.Contains(cfg.Server.WebAuth.PasswordHash, "enough") {
		t.Errorf("stored sign-in = %+v", cfg.Server.WebAuth)
	}
}

func TestChangePasswordFromABrowserNeedsTheCurrentOne(t *testing.T) {
	f := newWebFixture(t, true)
	mine := f.signIn(t, wreq{body: `{"username":"admin","password":"` + webTestPass + `"}`})
	other := f.signIn(t, wreq{body: `{"username":"admin","password":"` + webTestPass + `"}`, remote: webRemoteAddr})

	put := func(current string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(SetPasswordBody{Username: "admin", NewPassword: "another good password", CurrentPassword: current})
		return f.do(t, wreq{method: http.MethodPut, path: "/v1/auth/password", body: string(body), cookie: mine})
	}
	for _, current := range []string{"", "not it"} {
		w := put(current)
		assertProblem(t, w, http.StatusForbidden)
		if !strings.Contains(w.Body.String(), "auth.wrong_password") {
			t.Errorf("current %q: body %s", current, w.Body)
		}
	}
	w := put(webTestPass)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	// This session stays, the other one ends.
	f.json(t, wreq{method: http.MethodGet, path: "/v1/auth/whoami", cookie: mine}, http.StatusOK, nil)
	assertProblem(t, f.do(t, wreq{method: http.MethodGet, path: "/v1/auth/whoami", cookie: other}), http.StatusUnauthorized)
	// The old password is gone.
	assertProblem(t, f.do(t, wreq{method: http.MethodPost, path: "/v1/auth/login", body: `{"username":"admin","password":"` + webTestPass + `"}`}), http.StatusUnauthorized)
	f.signIn(t, wreq{body: `{"username":"admin","password":"another good password"}`})
}

func TestClearPasswordNeedsAToken(t *testing.T) {
	f := newWebFixture(t, false)
	f.json(t, wreq{method: http.MethodPut, path: "/v1/auth/password", body: `{"username":"admin","newPassword":"a long enough password"}`, token: testToken}, http.StatusOK, nil)
	cookie := f.signIn(t, wreq{body: `{"username":"admin","password":"a long enough password"}`})

	// A browser session may not remove the password that protects it.
	w := f.do(t, wreq{method: http.MethodDelete, path: "/v1/auth/password", cookie: cookie})
	assertProblem(t, w, http.StatusForbidden)
	if !strings.Contains(w.Body.String(), "auth.token_required") {
		t.Errorf("body = %s", w.Body)
	}
	if f.s.webCreds.Load() == nil {
		t.Fatal("a browser session removed the password")
	}

	var out WebPasswordState
	f.json(t, wreq{method: http.MethodDelete, path: "/v1/auth/password", token: testToken}, http.StatusOK, &out)
	if out.PasswordSet || out.SessionsRevoked != 1 {
		t.Errorf("state = %+v", out)
	}
	assertProblem(t, f.do(t, wreq{method: http.MethodGet, path: "/v1/auth/whoami", cookie: cookie}), http.StatusUnauthorized)
	// Back to: this machine walks in, others get no UI; tokens work throughout.
	if got := f.state(t, wreq{remote: webRemoteAddr}); got.PasswordSet || got.WebEnabled {
		t.Errorf("remote state after clearing = %+v", got)
	}
	f.json(t, wreq{method: http.MethodGet, path: "/v1/auth/whoami", token: testToken, remote: webRemoteAddr}, http.StatusOK, nil)
	// Clearing again is fine.
	f.json(t, wreq{method: http.MethodDelete, path: "/v1/auth/password", token: testToken}, http.StatusOK, nil)
}

func TestWebSessionsListAndRevoke(t *testing.T) {
	f := newWebFixture(t, true)
	a := f.signIn(t, wreq{body: `{"username":"admin","password":"` + webTestPass + `"}`, headers: map[string]string{"User-Agent": "Firefox/130"}})
	f.signIn(t, wreq{body: `{"username":"admin","password":"` + webTestPass + `"}`, remote: webRemoteAddr})

	var list WebSessionList
	f.json(t, wreq{method: http.MethodGet, path: "/v1/auth/sessions", cookie: a}, http.StatusOK, &list)
	if len(list.Sessions) != 2 {
		t.Fatalf("sessions = %+v, want 2", list.Sessions)
	}
	var mine, theirs WebSession
	for _, s := range list.Sessions {
		if s.Current {
			mine = s
		} else {
			theirs = s
		}
	}
	if mine.UserAgent != "Firefox/130" || mine.RemoteAddr != "127.0.0.1" || theirs.RemoteAddr != "192.168.1.20" || theirs.Username != "admin" {
		t.Errorf("mine = %+v, theirs = %+v", mine, theirs)
	}
	if raw := f.do(t, wreq{method: http.MethodGet, path: "/v1/auth/sessions", cookie: a}).Body.String(); strings.Contains(raw, a) {
		t.Error("the session list leaks a secret")
	}

	f.json(t, wreq{method: http.MethodDelete, path: "/v1/auth/sessions/" + theirs.ID, token: testToken}, http.StatusNoContent, nil)
	assertProblem(t, f.do(t, wreq{method: http.MethodDelete, path: "/v1/auth/sessions/" + theirs.ID, token: testToken}), http.StatusNotFound)
	f.json(t, wreq{method: http.MethodGet, path: "/v1/auth/sessions", token: testToken}, http.StatusOK, &list)
	if len(list.Sessions) != 1 || list.Sessions[0].ID != mine.ID || list.Sessions[0].Current {
		t.Errorf("after revoking: %+v (a token is not a session, so nothing is current)", list.Sessions)
	}
}

func TestLogout(t *testing.T) {
	f := newWebFixture(t, false)
	cookie := f.signIn(t, wreq{})
	w := f.do(t, wreq{method: http.MethodPost, path: "/v1/auth/logout", cookie: cookie})
	if w.Code != http.StatusNoContent {
		t.Fatalf("status %d", w.Code)
	}
	if c := sessionCookieOf(t, w); c.Value != "" || c.MaxAge >= 0 {
		t.Errorf("logout cookie = %+v, want cleared", c)
	}
	assertProblem(t, f.do(t, wreq{method: http.MethodGet, path: "/v1/auth/whoami", cookie: cookie}), http.StatusUnauthorized)
	// Logging out when not signed in is not an error.
	if w := f.do(t, wreq{method: http.MethodPost, path: "/v1/auth/logout"}); w.Code != http.StatusNoContent {
		t.Errorf("logout without a session: status %d", w.Code)
	}
}

// A cookie rides along with any request a page makes, so a request that comes
// from another site must be refused even though the cookie is valid.
func TestCookieRequestFromAnotherSiteIsRefused(t *testing.T) {
	f := newWebFixture(t, false)
	cookie := f.signIn(t, wreq{})
	cross := map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example.com"}
	for _, path := range []string{"/v1/auth/logout", "/v1/auth/login"} {
		w := f.do(t, wreq{method: http.MethodPost, path: path, cookie: cookie, headers: cross, body: `{}`})
		if w.Code != http.StatusForbidden {
			t.Errorf("POST %s from another site: status %d, want 403", path, w.Code)
		}
	}
	w := f.do(t, wreq{method: http.MethodPut, path: "/v1/auth/password", cookie: cookie, headers: cross, body: `{"username":"x","newPassword":"a long enough password"}`})
	if w.Code != http.StatusForbidden {
		t.Errorf("PUT password from another site: status %d, want 403", w.Code)
	}
	if f.s.webCreds.Load() != nil {
		t.Error("a cross-site request set a password")
	}
	// The same request from the page itself is fine.
	same := map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": "http://127.0.0.1:17171"}
	if w := f.do(t, wreq{method: http.MethodPost, path: "/v1/auth/logout", cookie: cookie, headers: same}); w.Code != http.StatusNoContent {
		t.Errorf("same-origin logout: status %d", w.Code)
	}
}

func TestWebAuthWithoutSessionsAnswers503(t *testing.T) {
	cfg := config.Default()
	s, err := New(&cfg, Deps{Token: testToken, Version: testVersion})
	if err != nil {
		t.Fatal(err)
	}
	f := &webFixture{s: s, cfg: &cfg}
	assertProblem(t, f.do(t, wreq{method: http.MethodPost, path: "/v1/auth/login", body: `{}`}), http.StatusServiceUnavailable)
	assertProblem(t, f.do(t, wreq{method: http.MethodGet, path: "/v1/auth/sessions", token: testToken}), http.StatusServiceUnavailable)
}

// What a browser session is: a way into the web UI. It must not be a way to
// mint the token that undoes the password guarding it.
func TestABrowserSessionCannotManageTokens(t *testing.T) {
	f := newWebFixture(t, true)
	cookie := f.signIn(t, wreq{body: `{"username":"admin","password":"` + webTestPass + `"}`})
	var made CreatedToken
	f.json(t, wreq{method: http.MethodPost, path: "/v1/auth/tokens", body: `{"name":"x","scope":"admin"}`, token: testToken}, http.StatusCreated, &made)
	for name, q := range map[string]wreq{
		"create": {method: http.MethodPost, path: "/v1/auth/tokens", body: `{"name":"y","scope":"admin"}`},
		"rotate": {method: http.MethodPost, path: "/v1/auth/token/rotate"},
		"delete": {method: http.MethodDelete, path: "/v1/auth/tokens/anything"},
	} {
		q.cookie = cookie
		w := f.do(t, q)
		assertProblem(t, w, http.StatusForbidden)
		if !strings.Contains(w.Body.String(), "auth.token_required") {
			t.Errorf("%s: body %s lacks auth.token_required", name, w.Body)
		}
	}
	// A token still can, and the session may still read the list.
	f.json(t, wreq{method: http.MethodDelete, path: "/v1/auth/tokens/" + made.Info.ID, token: testToken}, http.StatusNoContent, nil)
	f.json(t, wreq{method: http.MethodGet, path: "/v1/auth/tokens", cookie: cookie}, http.StatusOK, nil)
}

func TestGuessingTheCurrentPasswordIsThrottled(t *testing.T) {
	f := newWebFixture(t, true)
	cookie := f.signIn(t, wreq{body: `{"username":"admin","password":"` + webTestPass + `"}`})
	try := func(current string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(SetPasswordBody{Username: "admin", NewPassword: "another good password", CurrentPassword: current})
		return f.do(t, wreq{method: http.MethodPut, path: "/v1/auth/password", body: string(body), cookie: cookie})
	}
	for i := range loginFreeAttempts {
		if w := try("wrong guess"); w.Code != http.StatusForbidden {
			t.Fatalf("guess %d: status %d, want 403", i+1, w.Code)
		}
	}
	assertProblem(t, try("wrong guess"), http.StatusTooManyRequests)
	// Even the right one waits: the point is to make guessing slow.
	assertProblem(t, try(webTestPass), http.StatusTooManyRequests)
}

func TestThrottleKeysAnIPv6AddressByItsSlash64(t *testing.T) {
	a := throttleKey("[2001:db8:1:2:aaaa:bbbb:cccc:dddd]:5000")
	b := throttleKey("[2001:db8:1:2:1111:2222:3333:4444]:6000")
	c := throttleKey("[2001:db8:1:3::1]:5000")
	if a != b || a == c {
		t.Errorf("keys %q %q %q: one /64 must share a key, another must not", a, b, c)
	}
	if throttleKey("192.0.2.7:1") != "192.0.2.7" || throttleKey("[::ffff:192.0.2.7]:1") != "192.0.2.7" {
		t.Errorf("IPv4 keys: %q %q", throttleKey("192.0.2.7:1"), throttleKey("[::ffff:192.0.2.7]:1"))
	}
}

func TestAFullThrottleTableStillCounts(t *testing.T) {
	th := newLoginThrottle()
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	th.clock = func() time.Time { return now }
	for i := range loginMaxTracked {
		now = now.Add(time.Millisecond)
		th.fail(fmt.Sprintf("10.0.%d.%d", i/256, i%256))
	}
	// A new address after the table is full is counted, not waved through.
	now = now.Add(time.Second)
	for range loginFreeAttempts {
		th.fail("203.0.113.5")
	}
	if th.wait("203.0.113.5") <= 0 {
		t.Error("a full table switched the throttle off")
	}
	if len(th.entries) > loginMaxTracked {
		t.Errorf("%d entries: the table grew past its bound", len(th.entries))
	}
}

func TestPasswordChecksRunAFewAtATime(t *testing.T) {
	th := newLoginThrottle()
	var releases []func()
	for range loginMaxChecks {
		r, err := th.acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, r)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := th.acquire(ctx); err == nil {
		t.Error("a fifth check ran while four were running")
	}
	releases[0]()
	if r, err := th.acquire(t.Context()); err != nil {
		t.Errorf("a freed slot was not usable: %v", err)
	} else {
		r()
	}
}
