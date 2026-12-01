package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sabadia/dlm-server/internal/auth"
	"github.com/sabadia/dlm-server/internal/config"
	"github.com/sabadia/dlm-server/internal/webauth"
)

const tagWebAuth = "web-auth"

// loginPath is the one path the login throttle guards.
const loginPath = "/v1/auth/login"

// Sign-in attempts: after loginFreeAttempts failures from one address, each
// further failure doubles the wait before the next try, up to loginMaxWait.
const (
	loginFreeAttempts = 5
	loginMaxWait      = 15 * time.Minute
	loginForget       = time.Hour
	loginMaxTracked   = 4096
	loginMaxChecks    = 4
)

// webCredentials is the browser sign-in the running daemon enforces. It starts
// as server.web_auth of the config and changes when a password is set, which
// takes effect at once (unlike the boot settings).
type webCredentials struct {
	username string
	hash     string
}

func credentialsOf(c config.WebAuthConfig) *webCredentials {
	if !c.Set() {
		return nil
	}
	return &webCredentials{username: c.Username, hash: c.PasswordHash}
}

// --- who is asking --------------------------------------------------------

type (
	trulyLocalKey struct{}
	clientKey     struct{}
)

// client is what the sign-in records about a request.
type client struct{ addr, userAgent string }

// TrulyLocal reports whether the request came from the machine the daemon runs
// on and was not relayed: the connection is loopback, the Host is a loopback
// name (which a DNS-rebinding page cannot arrange) and no proxy header says the
// request really came from elsewhere. It is what lets a browser in without a
// password.
func TrulyLocal(ctx context.Context) bool {
	ok, _ := ctx.Value(trulyLocalKey{}).(bool)
	return ok
}

// isTrulyLocal computes TrulyLocal for a request.
func isTrulyLocal(r *http.Request) bool {
	if !isLoopbackRemote(r.RemoteAddr) {
		return false
	}
	for _, h := range []string{
		"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Forwarded-Port", "X-Original-Forwarded-For",
		"X-Real-Ip", "Via", "Cf-Connecting-Ip", "True-Client-Ip",
	} {
		if r.Header.Get(h) != "" {
			return false
		}
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func clientOf(ctx context.Context) client {
	c, _ := ctx.Value(clientKey{}).(client)
	return c
}

// throttleKey is what the sign-in throttle counts attempts against: the address,
// except that an IPv6 address stands for its whole /64, which one machine can
// rotate through freely.
func throttleKey(addr string) string {
	ip, err := netip.ParseAddr(remoteIP(addr))
	if err != nil {
		return remoteIP(addr)
	}
	ip = ip.Unmap()
	if ip.Is6() {
		if p, err := ip.Prefix(64); err == nil {
			return p.String()
		}
	}
	return ip.String()
}

func remoteIP(addr string) string {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}

// --- login throttle -------------------------------------------------------

// loginThrottle slows down password guessing from one address. Its state is
// in memory: a restart forgets it, which is as long as an attacker could ask
// anyway.
type loginThrottle struct {
	clock func() time.Time
	// slots bounds the password checks running at once: each takes 64 MiB, so
	// a flood of sign-ins must queue, not exhaust the machine's memory.
	slots chan struct{}

	mu      sync.Mutex
	entries map[string]*throttleEntry
}

type throttleEntry struct {
	fails int
	until time.Time // no attempt is taken before this
	last  time.Time
}

func newLoginThrottle() *loginThrottle {
	return &loginThrottle{clock: time.Now, slots: make(chan struct{}, loginMaxChecks), entries: map[string]*throttleEntry{}}
}

// wait returns how long the address must wait before it may try again (zero
// when it may try now).
func (t *loginThrottle) wait(ip string) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.entries[ip]
	if e == nil {
		return 0
	}
	return max(e.until.Sub(t.clock()), 0)
}

// fail records a wrong attempt.
func (t *loginThrottle) fail(ip string) {
	now := t.clock()
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, known := t.entries[ip]; !known && len(t.entries) >= loginMaxTracked {
		// Make room by dropping the address that has been quiet longest. Never
		// refuse to count: a full table must not switch the throttle off.
		var oldest string
		var oldestAt time.Time
		for k, e := range t.entries {
			if oldest == "" || e.last.Before(oldestAt) {
				oldest, oldestAt = k, e.last
			}
		}
		delete(t.entries, oldest)
	}
	e := t.entries[ip]
	if e == nil || now.Sub(e.last) > loginForget {
		e = &throttleEntry{}
		t.entries[ip] = e
	}
	e.fails++
	e.last = now
	if e.fails >= loginFreeAttempts {
		d := time.Second << min(e.fails-loginFreeAttempts, 20)
		e.until = now.Add(min(d, loginMaxWait))
	}
}

// reset forgets the address after a good sign-in.
func (t *loginThrottle) reset(ip string) {
	t.mu.Lock()
	delete(t.entries, ip)
	t.mu.Unlock()
}

// throttleLogin answers 429 for a sign-in from an address that must wait.
func (s *Server) throttleLogin(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost || r.URL.Path != loginPath {
		return true
	}
	d := s.login.wait(throttleKey(r.RemoteAddr))
	if d <= 0 {
		return true
	}
	secs := strconv.Itoa(max(int((d+time.Second-1)/time.Second), 1))
	w.Header().Set("Retry-After", secs)
	writeCodedProblem(w, http.StatusTooManyRequests, "auth.too_many_attempts", "too many failed sign-ins; try again in "+secs+" s")
	return false
}

// --- cookie ---------------------------------------------------------------

func (s *Server) sessionCookie(value string, expires time.Time) string {
	// Secure only when this daemon terminates TLS: on plain http (the default, on
	// this machine) some browsers would not store a Secure cookie at all.
	c := &http.Cookie{ //nolint:gosec // Secure follows whether the daemon serves TLS
		Name: auth.SessionCookie, Value: value, Path: "/", Expires: expires,
		HttpOnly: true, Secure: s.cfg.TLSEnabled(), SameSite: http.SameSiteStrictMode,
	}
	if value == "" {
		c.MaxAge = -1
	}
	return c.String()
}

// sessionPrincipal checks the session cookie of a request.
func (s *Server) sessionPrincipal(r *http.Request) (auth.Principal, bool) {
	if s.sessions == nil {
		return auth.Principal{}, false
	}
	c, err := r.Cookie(auth.SessionCookie)
	if err != nil {
		return auth.Principal{}, false
	}
	sess, ok := s.sessions.Authenticate(r.Context(), c.Value)
	if !ok {
		return auth.Principal{}, false
	}
	return auth.Principal{ID: sess.ID, Name: "web:" + sess.Username, Scope: auth.ScopeAdmin, Web: true}, true
}

// --- operations -----------------------------------------------------------

// SessionInfo is the response of get-auth-session.
type SessionInfo struct {
	Authenticated bool   `json:"authenticated" doc:"Whether the request already carries a valid token or browser session."`
	Method        string `json:"method,omitempty" enum:"token,session" doc:"How the request is signed in, when it is."`
	User          string `json:"user,omitempty" doc:"The signed-in user's name, for a browser session."`
	PasswordSet   bool   `json:"passwordSet" doc:"Whether a web username and password are set."`
	LoginRequired bool   `json:"loginRequired" doc:"A username and password are needed to get in."`
	AutoLogin     bool   `json:"autoLogin" doc:"login works without credentials: the request is from this machine and no password is set."`
	WebEnabled    bool   `json:"webEnabled" doc:"Whether the web UI is available to this request. It is not for another machine until a password is set."`
	Local         bool   `json:"local" doc:"Whether the request came from the machine the daemon runs on, without being relayed."`
	TLS           bool   `json:"tls" doc:"Whether the connection is encrypted."`
}

// LoginBody is the request of web-login.
type LoginBody struct {
	Username string `json:"username,omitempty" maxLength:"256" doc:"The web username. Leave it out only on this machine while no password is set."`
	Password string `json:"password,omitempty" maxLength:"1024" doc:"The web password."`
}

// LoginResult is the response of web-login.
type LoginResult struct {
	User      string    `json:"user" doc:"The signed-in user."`
	ExpiresAt time.Time `json:"expiresAt" doc:"When the session ends if it is not used (it moves out with use)."`
}

// SetPasswordBody is the request of set-web-password.
type SetPasswordBody struct {
	Username        string `json:"username" minLength:"1" maxLength:"64" doc:"The web username."`
	NewPassword     string `json:"newPassword" minLength:"1" maxLength:"1024" doc:"The new password: at least 10 characters."`
	CurrentPassword string `json:"currentPassword,omitempty" maxLength:"1024" doc:"The present password. A browser session must give it to change the password; an API token need not."`
}

// WebPasswordState is the response of set-web-password and clear-web-password.
type WebPasswordState struct {
	PasswordSet     bool   `json:"passwordSet"`
	Username        string `json:"username,omitempty"`
	SessionsRevoked int    `json:"sessionsRevoked" doc:"How many other browser sessions ended."`
}

// WebSessionList is the response of list-web-sessions.
type WebSessionList struct {
	Sessions []WebSession `json:"sessions" doc:"The live browser sessions, oldest first."`
}

// WebSession is one listed browser session.
type WebSession struct {
	auth.Session
	Current bool `json:"current" doc:"Whether this is the session of the request."`
}

func (s *Server) registerWebAuth() {
	RegisterPublic(s, huma.Operation{
		OperationID: "get-auth-session",
		Method:      http.MethodGet,
		Path:        "/v1/auth/session",
		Summary:     "Sign-in state of the web UI",
		Description: "Tells a browser whether it is signed in and what it must do to get in: log in with a password, or (on this machine, with no password set) with none. " +
			"Another machine is not served the web UI until a password is set. Does not require authentication.",
		Tags: []string{tagWebAuth},
	}, s.getAuthSession)

	RegisterPublic(s, huma.Operation{
		OperationID: "web-login",
		Method:      http.MethodPost,
		Path:        loginPath,
		Summary:     "Sign in to the web UI",
		Description: "Checks the web username and password and starts a browser session, carried by an HttpOnly, SameSite=Strict cookie. " +
			"On this machine, while no password is set, an empty body signs in without one. After five wrong attempts from one address, further attempts wait longer and longer (429 with Retry-After). " +
			"The API itself keeps accepting bearer tokens whether or not a password is set.",
		Tags:   []string{tagWebAuth},
		Errors: []int{http.StatusForbidden, http.StatusTooManyRequests, http.StatusServiceUnavailable},
	}, s.webLogin)

	RegisterPublic(s, huma.Operation{
		OperationID:   "web-logout",
		Method:        http.MethodPost,
		Path:          "/v1/auth/logout",
		Summary:       "Sign out of the web UI",
		Description:   "Ends the browser session of the request, if it has one, and clears the cookie.",
		Tags:          []string{tagWebAuth},
		DefaultStatus: http.StatusNoContent,
	}, s.webLogout)

	Register(s, huma.Operation{
		OperationID: "set-web-password",
		Method:      http.MethodPut,
		Path:        "/v1/auth/password",
		Summary:     "Set the web username and password",
		Description: "Sets or changes the web username and password. The change applies at once and ends every other browser session. " +
			"A browser session must give the current password; an admin token need not. Needs an admin token or session.",
		Tags:   []string{tagWebAuth},
		Errors: []int{http.StatusForbidden, http.StatusUnprocessableEntity, http.StatusServiceUnavailable},
	}, s.setWebPassword)

	Register(s, huma.Operation{
		OperationID: "clear-web-password",
		Method:      http.MethodDelete,
		Path:        "/v1/auth/password",
		Summary:     "Remove the web password",
		Description: "Removes the web username and password and ends every browser session. Bearer tokens keep working. From then on only this machine may use the web UI, without a password. " +
			"Needs an admin token: a browser session may not remove its own password.",
		Tags:   []string{tagWebAuth},
		Errors: []int{http.StatusForbidden, http.StatusServiceUnavailable},
	}, s.clearWebPassword)

	Register(s, huma.Operation{
		OperationID: "list-web-sessions",
		Method:      http.MethodGet,
		Path:        "/v1/auth/sessions",
		Summary:     "List browser sessions",
		Description: "The live web UI sessions with who, from where and when. Needs an admin token or session.",
		Tags:        []string{tagWebAuth},
		Errors:      []int{http.StatusForbidden, http.StatusServiceUnavailable},
	}, s.listWebSessions)

	Register(s, huma.Operation{
		OperationID:   "delete-web-session",
		Method:        http.MethodDelete,
		Path:          "/v1/auth/sessions/{id}",
		Summary:       "End a browser session",
		Description:   "Ends the session at once. Needs an admin token or session.",
		Tags:          []string{tagWebAuth},
		DefaultStatus: http.StatusNoContent,
		Errors:        []int{http.StatusForbidden, http.StatusNotFound, http.StatusServiceUnavailable},
	}, s.deleteWebSession)
}

func (s *Server) getAuthSession(ctx context.Context, _ *struct{}) (*struct{ Body SessionInfo }, error) {
	creds := s.webCreds.Load()
	local := TrulyLocal(ctx)
	info := SessionInfo{PasswordSet: creds != nil, Local: local, TLS: s.cfg.TLSEnabled()}
	if p, ok := PrincipalOf(ctx); ok {
		info.Authenticated = true
		if p.Web {
			info.Method, info.User = "session", strings.TrimPrefix(p.Name, "web:")
		} else {
			info.Method = "token"
		}
	}
	info.WebEnabled = info.PasswordSet || local
	info.LoginRequired = !info.Authenticated && info.PasswordSet
	info.AutoLogin = !info.Authenticated && !info.PasswordSet && local
	return &struct{ Body SessionInfo }{Body: info}, nil
}

type loginOutput struct {
	SetCookie string `header:"Set-Cookie"`
	Body      LoginResult
}

// newDummyHash returns a function that makes, on first use, a hash checked
// when the username is wrong, so a wrong username costs as much time as a wrong
// password. It is made on demand because hashing takes a moment and memory.
func newDummyHash() func() string {
	return sync.OnceValue(func() string {
		h, err := webauth.Hash("dlm: a password nobody has")
		if err != nil {
			return ""
		}
		return h
	})
}

func (s *Server) webLogin(ctx context.Context, in *struct{ Body LoginBody }) (*loginOutput, error) {
	if s.sessions == nil {
		return nil, errServicesUnavailable()
	}
	c := clientOf(ctx)
	ip := remoteIP(c.addr)
	key := throttleKey(c.addr)
	user := "local"
	if creds := s.webCreds.Load(); creds != nil {
		release, err := s.login.acquire(ctx)
		if err != nil {
			return nil, s.fail(ctx, "web-login", err, locBody)
		}
		defer release()
		// Requests that arrived together all passed the check at the door;
		// the one that is let through here sees what the others recorded.
		if d := s.login.wait(key); d > 0 {
			return nil, tooMany(d)
		}
		sameUser := webauth.SameUsername(in.Body.Username, creds.username)
		hash := creds.hash
		if !sameUser {
			hash = s.dummyHash()
		}
		okPass := webauth.Verify(hash, in.Body.Password)
		if !sameUser || !okPass {
			s.login.fail(key)
			s.log.WarnContext(ctx, "web sign-in refused", "remote", ip)
			return nil, newProblem(http.StatusUnauthorized, "wrong username or password").withCode("auth.invalid_credentials", nil)
		}
		s.login.reset(key)
		user = creds.username
	} else if !TrulyLocal(ctx) {
		return nil, newProblem(http.StatusForbidden, "the web UI is not available from other machines until a password is set; run `dlm web password set` on the machine").
			withCode("auth.password_required", nil)
	}
	secret, sess, err := s.sessions.Create(ctx, user, c.userAgent, c.addr)
	if err != nil {
		return nil, s.fail(ctx, "web-login", err, locBody)
	}
	s.log.InfoContext(ctx, "web sign-in", "user", user, "remote", ip)
	return &loginOutput{SetCookie: s.sessionCookie(secret, sess.ExpiresAt), Body: LoginResult{User: user, ExpiresAt: sess.ExpiresAt}}, nil
}

type logoutOutput struct {
	SetCookie string `header:"Set-Cookie"`
}

func (s *Server) webLogout(ctx context.Context, _ *struct{}) (*logoutOutput, error) {
	if p, ok := PrincipalOf(ctx); ok && p.Web && s.sessions != nil {
		_ = s.sessions.Revoke(ctx, p.ID) //nolint:errcheck // signing out is best effort: the cookie is cleared either way
	}
	return &logoutOutput{SetCookie: s.sessionCookie("", time.Unix(0, 0))}, nil
}

func (s *Server) setWebPassword(ctx context.Context, in *struct{ Body SetPasswordBody }) (*struct{ Body WebPasswordState }, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if s.sessions == nil {
		return nil, errServicesUnavailable()
	}
	body := in.Body
	if err := webauth.CheckUsername(body.Username); err != nil {
		return nil, newProblem(http.StatusUnprocessableEntity, err.Error(), &huma.ErrorDetail{Message: err.Error(), Location: "body.username"}).withCode("auth.invalid_username", nil)
	}
	if err := webauth.CheckPassword(body.NewPassword); err != nil {
		return nil, newProblem(http.StatusUnprocessableEntity, err.Error(), &huma.ErrorDetail{Message: err.Error(), Location: "body.newPassword"}).withCode("auth.weak_password", nil)
	}
	p, _ := PrincipalOf(ctx)
	if creds := s.webCreds.Load(); creds != nil && p.Web {
		// A stolen session must not be a way to guess the password unthrottled.
		key := throttleKey(clientOf(ctx).addr)
		release, err := s.login.acquire(ctx)
		if err != nil {
			return nil, s.fail(ctx, "set-web-password", err, locBody)
		}
		defer release()
		if d := s.login.wait(key); d > 0 {
			return nil, tooMany(d)
		}
		if !webauth.Verify(creds.hash, body.CurrentPassword) {
			s.login.fail(key)
			return nil, newProblem(http.StatusForbidden, "the current password is wrong").withCode("auth.wrong_password", nil)
		}
		s.login.reset(key)
	}
	hash, err := webauth.Hash(body.NewPassword)
	if err != nil {
		return nil, s.fail(ctx, "set-web-password", err, locBody)
	}
	configMu.Lock()
	defer configMu.Unlock()
	if err := s.cfg.SetWebAuth(body.Username, hash); err != nil {
		var pe *config.PatchError
		if errors.As(err, &pe) {
			return nil, newProblem(http.StatusUnprocessableEntity, pe.Message).withCode(pe.Code, nil)
		}
		return nil, s.fail(ctx, "set-web-password", err, locBody)
	}
	s.webCreds.Store(&webCredentials{username: body.Username, hash: hash})
	keep := ""
	if p.Web {
		keep = p.ID
	}
	n, err := s.sessions.RevokeAllExcept(ctx, keep)
	if err != nil {
		return nil, s.fail(ctx, "set-web-password", err, locBody)
	}
	s.log.InfoContext(ctx, "the web password was set", "user", body.Username, "sessions_ended", n)
	return &struct{ Body WebPasswordState }{Body: WebPasswordState{PasswordSet: true, Username: body.Username, SessionsRevoked: n}}, nil
}

func (s *Server) clearWebPassword(ctx context.Context, _ *struct{}) (*struct{ Body WebPasswordState }, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if s.sessions == nil {
		return nil, errServicesUnavailable()
	}
	if p, _ := PrincipalOf(ctx); p.Web {
		return nil, newProblem(http.StatusForbidden, "removing the password needs an API token, not a browser session; use `dlm web password clear`").withCode("auth.token_required", nil)
	}
	configMu.Lock()
	defer configMu.Unlock()
	if err := s.cfg.ClearWebAuth(); err != nil {
		var pe *config.PatchError
		if errors.As(err, &pe) {
			return nil, newProblem(http.StatusUnprocessableEntity, pe.Message).withCode(pe.Code, nil)
		}
		return nil, s.fail(ctx, "clear-web-password", err, locBody)
	}
	s.webCreds.Store(nil)
	n, err := s.sessions.RevokeAllExcept(ctx, "")
	if err != nil {
		return nil, s.fail(ctx, "clear-web-password", err, locBody)
	}
	s.log.InfoContext(ctx, "the web password was removed", "sessions_ended", n)
	return &struct{ Body WebPasswordState }{Body: WebPasswordState{SessionsRevoked: n}}, nil
}

func (s *Server) listWebSessions(ctx context.Context, _ *struct{}) (*struct{ Body WebSessionList }, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if s.sessions == nil {
		return nil, errServicesUnavailable()
	}
	p, _ := PrincipalOf(ctx)
	list := s.sessions.List()
	out := WebSessionList{Sessions: make([]WebSession, 0, len(list))}
	for _, sess := range list {
		out.Sessions = append(out.Sessions, WebSession{Session: sess, Current: p.Web && p.ID == sess.ID})
	}
	return &struct{ Body WebSessionList }{Body: out}, nil
}

func (s *Server) deleteWebSession(ctx context.Context, in *struct {
	ID string `path:"id"`
},
) (*struct{}, error) {
	if err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if s.sessions == nil {
		return nil, errServicesUnavailable()
	}
	if err := s.sessions.Revoke(ctx, in.ID); err != nil {
		if errors.Is(err, auth.ErrSessionNotFound) {
			return nil, newProblem(http.StatusNotFound, "no such browser session").withCode("auth.session_not_found", nil)
		}
		return nil, s.fail(ctx, "delete-web-session", err, locBody)
	}
	return nil, nil
}

// acquire waits for one of the password-check slots; release gives it back.
func (t *loginThrottle) acquire(ctx context.Context) (release func(), err error) {
	select {
	case t.slots <- struct{}{}:
		return func() { <-t.slots }, nil
	case <-ctx.Done():
		return nil, ctx.Err() //nolint:wrapcheck // the caller's own cancellation
	}
}

// tooMany is the answer for an address that must wait.
func tooMany(d time.Duration) error {
	secs := max(int((d+time.Second-1)/time.Second), 1)
	return newProblem(http.StatusTooManyRequests, "too many failed sign-ins; try again in "+strconv.Itoa(secs)+" s").withCode("auth.too_many_attempts", nil)
}
