package client

import (
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// WithTLSFingerprint makes the client trust the daemon's certificate by its
// fingerprint ("sha256:<hex>" of the leaf certificate, as `dlm tls init` prints
// it and runtime.json publishes it) instead of by a certificate authority. It is
// how a client talks to a daemon with a self-signed certificate. New fails for a
// malformed fingerprint. The pin replaces the HTTP client, so it overrides
// WithHTTPClient.
func WithTLSFingerprint(fingerprint string) Option {
	return func(c *Client) { c.pin = strings.TrimSpace(fingerprint) }
}

// pinnedHTTPClient returns an HTTP client that accepts only a server whose
// leaf certificate has the given fingerprint.
func pinnedHTTPClient(fingerprint string) (*http.Client, error) {
	hexSum, ok := strings.CutPrefix(strings.ToLower(fingerprint), "sha256:")
	if !ok {
		return nil, fmt.Errorf("client: TLS fingerprint %q: want sha256:<64 hex digits>", fingerprint)
	}
	want, err := hex.DecodeString(strings.ReplaceAll(hexSum, ":", ""))
	if err != nil || len(want) != sha256.Size {
		return nil, fmt.Errorf("client: TLS fingerprint %q: want sha256:<64 hex digits>", fingerprint)
	}
	tr, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("client: the default HTTP transport is not an *http.Transport")
	}
	tr = tr.Clone()
	tr.TLSClientConfig = &tls.Config{
		MinVersion: tls.VersionTLS12,
		// The certificate authorities and the host name are not consulted: the
		// pin below is the whole check, and it is stricter (one exact certificate).
		InsecureSkipVerify: true, //nolint:gosec // replaced by VerifyConnection
		// VerifyConnection, not VerifyPeerCertificate: it also runs when a
		// session is resumed, so no connection skips the pin.
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("client: the daemon sent no certificate")
			}
			sum := sha256.Sum256(cs.PeerCertificates[0].Raw)
			if subtle.ConstantTimeCompare(sum[:], want) != 1 {
				return fmt.Errorf("client: the daemon's certificate (sha256:%s) is not the pinned one", hex.EncodeToString(sum[:]))
			}
			return nil
		},
	}
	return &http.Client{Transport: tr}, nil
}
