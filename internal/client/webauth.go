package client

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// SessionInfo is the answer of get-auth-session: what a browser must do to get
// into the web UI.
type SessionInfo struct {
	Authenticated bool   `json:"authenticated"`
	Method        string `json:"method,omitempty"` // token or session
	User          string `json:"user,omitempty"`
	PasswordSet   bool   `json:"passwordSet"`
	LoginRequired bool   `json:"loginRequired"`
	AutoLogin     bool   `json:"autoLogin"`
	WebEnabled    bool   `json:"webEnabled"`
	Local         bool   `json:"local"`
	TLS           bool   `json:"tls"`
}

// AuthSession calls get-auth-session (GET /v1/auth/session).
func (c *Client) AuthSession(ctx context.Context) (*SessionInfo, error) {
	var out SessionInfo
	if err := c.do(ctx, http.MethodGet, "/v1/auth/session", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WebLoginResult is the answer of web-login.
type WebLoginResult struct {
	User      string    `json:"user"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// WebLogin calls web-login (POST /v1/auth/login). The session it starts lives
// in a cookie this client does not keep, so this only checks the credentials.
func (c *Client) WebLogin(ctx context.Context, username, password string) (*WebLoginResult, error) {
	body := struct {
		Username string `json:"username,omitempty"`
		Password string `json:"password,omitempty"`
	}{username, password}
	var out WebLoginResult
	if err := c.do(ctx, http.MethodPost, "/v1/auth/login", body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WebLogout calls web-logout (POST /v1/auth/logout).
func (c *Client) WebLogout(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/v1/auth/logout", nil, nil)
}

// WebPasswordState is the answer of set-web-password and clear-web-password.
type WebPasswordState struct {
	PasswordSet     bool   `json:"passwordSet"`
	Username        string `json:"username,omitempty"`
	SessionsRevoked int    `json:"sessionsRevoked"`
}

// SetWebPassword calls set-web-password (PUT /v1/auth/password).
func (c *Client) SetWebPassword(ctx context.Context, username, newPassword, currentPassword string) (*WebPasswordState, error) {
	body := struct {
		Username        string `json:"username"`
		NewPassword     string `json:"newPassword"`
		CurrentPassword string `json:"currentPassword,omitempty"`
	}{username, newPassword, currentPassword}
	var out WebPasswordState
	if err := c.do(ctx, http.MethodPut, "/v1/auth/password", body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ClearWebPassword calls clear-web-password (DELETE /v1/auth/password).
func (c *Client) ClearWebPassword(ctx context.Context) (*WebPasswordState, error) {
	var out WebPasswordState
	if err := c.do(ctx, http.MethodDelete, "/v1/auth/password", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WebSession is a browser session of the web UI as listed.
type WebSession struct {
	ID         string    `json:"id"`
	Username   string    `json:"username"`
	CreatedAt  time.Time `json:"createdAt"`
	LastSeenAt time.Time `json:"lastSeenAt"`
	ExpiresAt  time.Time `json:"expiresAt"`
	UserAgent  string    `json:"userAgent,omitempty"`
	RemoteAddr string    `json:"remoteAddr,omitempty"`
	Current    bool      `json:"current"`
}

// ListWebSessions calls list-web-sessions (GET /v1/auth/sessions).
func (c *Client) ListWebSessions(ctx context.Context) ([]WebSession, error) {
	var out struct {
		Sessions []WebSession `json:"sessions"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/auth/sessions", nil, &out); err != nil {
		return nil, err
	}
	return out.Sessions, nil
}

// DeleteWebSession calls delete-web-session (DELETE /v1/auth/sessions/{id}).
func (c *Client) DeleteWebSession(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/v1/auth/sessions/"+url.PathEscape(id), nil, nil)
}
