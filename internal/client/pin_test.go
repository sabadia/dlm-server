package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func fingerprintOf(srv *httptest.Server) string {
	sum := sha256.Sum256(srv.Certificate().Raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func tlsDaemon(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","version":"1","apiVersion":1,"minClientApi":1,"authenticated":false}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestPinnedClientTrustsOnlyThatCertificate(t *testing.T) {
	srv := tlsDaemon(t)

	// Without a pin a self-signed certificate is refused, as before.
	plain, err := New(srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plain.Health(context.Background()); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("unpinned: err = %v, want a certificate error", err)
	}

	pinned, err := New(srv.URL, "", WithTLSFingerprint(fingerprintOf(srv)))
	if err != nil {
		t.Fatal(err)
	}
	if h, err := pinned.Health(context.Background()); err != nil || h.Status != "ok" {
		t.Errorf("pinned to the right certificate: %+v, %v", h, err)
	}

	// The pin is one exact certificate: a daemon whose certificate differs is
	// refused (the test servers all share one certificate, so pin another one).
	other := sha256.Sum256([]byte("some other certificate"))
	wrong, err := New(srv.URL, "", WithTLSFingerprint("sha256:"+hex.EncodeToString(other[:])))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wrong.Health(context.Background()); err == nil || !strings.Contains(err.Error(), "not the pinned one") {
		t.Errorf("pinned to another certificate: err = %v, want a pin mismatch", err)
	}

	// Case and colons in the written fingerprint do not matter.
	fp := strings.ToUpper(strings.TrimPrefix(fingerprintOf(srv), "sha256:"))
	var colon []string
	for i := 0; i < len(fp); i += 2 {
		colon = append(colon, fp[i:i+2])
	}
	loose, err := New(srv.URL, "", WithTLSFingerprint("SHA256:"+strings.Join(colon, ":")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loose.Health(context.Background()); err != nil {
		t.Errorf("a differently written fingerprint: %v", err)
	}
}

func TestMalformedFingerprintIsRefusedByNew(t *testing.T) {
	for _, fp := range []string{"nonsense", "sha256:", "sha256:zz", "sha256:abcd", "md5:" + strings.Repeat("a", 32)} {
		if _, err := New("https://x.test", "", WithTLSFingerprint(fp)); err == nil || !strings.Contains(err.Error(), "fingerprint") {
			t.Errorf("fingerprint %q: err = %v, want a fingerprint error", fp, err)
		}
	}
}
