package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func loadWithFile(t *testing.T, fileContent string, env []string, flags ...string) (*Config, string) {
	t.Helper()
	home := t.TempDir()
	path := filepath.Join(home, "config", "config.yaml")
	if fileContent != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(fileContent), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := Load(LoadOptions{Environ: environ(append([]string{"DLM_HOME=" + home}, env...)...), Flags: newFlags(t, flags...)})
	if err != nil {
		t.Fatal(err)
	}
	return cfg, path
}

func entry(t *testing.T, v *View, key string) Entry {
	t.Helper()
	for _, e := range v.Entries {
		if e.Key == key {
			return e
		}
	}
	t.Fatalf("no entry %q", key)
	return Entry{}
}

func TestDescribeTellsTheSourceOfEveryValue(t *testing.T) {
	cfg, path := loadWithFile(t, "log:\n  level: debug\n  stderr: true\nserver:\n  shutdown_timeout: 30s\n",
		[]string{"DLM_LOG_STDERR=false", "DLM_SERVER_FS_ROOTS=" + os.TempDir()}, "--log-stderr=true")
	v, err := cfg.Describe()
	if err != nil {
		t.Fatal(err)
	}
	if v.File != path || !v.FileExists || v.FileError != "" || v.RestartPending {
		t.Errorf("view = %+v", v)
	}
	for key, want := range map[string]Source{
		"log.level":               SourceFile,
		"log.stderr":              SourceFlag, // the flag beats the environment and the file
		"server.fs_roots":         SourceEnv,
		"server.shutdown_timeout": SourceFile,
		"server.address":          SourceDefault,
		"torrent.dht":             SourceDefault,
		"http.tls_impersonation":  SourceDefault,
	} {
		if got := entry(t, v, key).Source; got != want {
			t.Errorf("%s: source %q, want %q", key, got, want)
		}
	}
	if e := entry(t, v, "server.shutdown_timeout"); e.Type != TypeDuration || e.Value != "30s" || e.Default != "10s" || !e.RestartRequired {
		t.Errorf("shutdown_timeout = %+v", e)
	}
	if e := entry(t, v, "server.fs_roots"); e.Type != TypeList {
		t.Errorf("fs_roots = %+v", e)
	}
	if e := entry(t, v, "log.max_size_mb"); e.Type != TypeInt || e.Value != int64(20) {
		t.Errorf("max_size_mb = %+v", e)
	}
	if e := entry(t, v, "home"); !e.ReadOnly {
		t.Errorf("home = %+v", e)
	}
}

func TestPatchWritesTheFileAndDescribeShowsWhatIsPending(t *testing.T) {
	cfg, path := loadWithFile(t, "# my config\nlog:\n  level: debug\nserver:\n  allowed_origins:\n    - chrome-extension://abc\n", []string{"DLM_LOG_FORMAT=text"})

	err := cfg.Patch(map[string]any{
		"log.level":               "warn",
		"log.format":              "json", // an environment variable overrides it, but the file is written all the same
		"torrent.dht":             false,
		"server.shutdown_timeout": "45s",
		"server.fs_roots":         []any{os.TempDir()},
		"log.max_size_mb":         float64(50),
		"server.allowed_origins":  nil, // back to the default
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"level: warn", "shutdown_timeout: 45s", "max_size_mb: 50", "dht: false"} {
		if !strings.Contains(text, want) {
			t.Errorf("file lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "chrome-extension") {
		t.Errorf("a removed key is still in the file:\n%s", text)
	}
	if fi, _ := os.Stat(path); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v", fi.Mode())
	}

	v, err := cfg.Describe()
	if err != nil {
		t.Fatal(err)
	}
	if !v.RestartPending {
		t.Error("a change was written but nothing is pending")
	}
	if e := entry(t, v, "log.level"); e.Value != "debug" || e.Pending != "warn" {
		t.Errorf("log.level = %+v: the running value stays, the file's is pending", e)
	}
	if e := entry(t, v, "log.format"); e.Source != SourceEnv || e.Pending != nil {
		t.Errorf("log.format = %+v: an environment variable overrides the file, so nothing is pending", e)
	}
	if pending, ok := entry(t, v, "server.allowed_origins").Pending.([]string); !ok || len(pending) != 0 {
		t.Errorf("allowed_origins = %+v: removing the key makes the default pending", entry(t, v, "server.allowed_origins"))
	}
	if e := entry(t, v, "server.shutdown_timeout"); e.Pending != "45s" {
		t.Errorf("shutdown_timeout = %+v", e)
	}

	// The next start picks it all up.
	again, err := Load(LoadOptions{Environ: environ("DLM_HOME=" + cfg.Home)})
	if err != nil {
		t.Fatal(err)
	}
	if again.Log.Level != "warn" || again.Torrent.DHT || again.Log.MaxSizeMB != 50 || len(again.Server.AllowedOrigins) != 0 {
		t.Errorf("reloaded: %+v", again)
	}
}

func TestPatchCreatesTheFile(t *testing.T) {
	cfg, path := loadWithFile(t, "", nil)
	if _, err := os.Stat(path); err == nil {
		t.Fatal("the file exists before the patch")
	}
	if err := cfg.Patch(map[string]any{"log.level": "error"}); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || !strings.Contains(string(data), "level: error") {
		t.Errorf("file = %q, %v", data, err)
	}
}

func TestPatchRefusesWhatIsWrongAndWritesNothing(t *testing.T) {
	original := "log:\n  level: debug\n"
	cfg, path := loadWithFile(t, original, nil)
	for name, tc := range map[string]struct {
		changes map[string]any
		key     string
		code    string
	}{
		"unknown key":         {map[string]any{"no.such": "x"}, "no.such", "config.unknown_key"},
		"read only":           {map[string]any{"paths.config_dir": "/elsewhere"}, "paths.config_dir", "config.read_only"},
		"home":                {map[string]any{"home": "/x"}, "home", "config.read_only"},
		"string for a bool":   {map[string]any{"torrent.dht": "yes"}, "torrent.dht", "config.bad_value"},
		"fraction for an int": {map[string]any{"log.max_size_mb": 1.5}, "log.max_size_mb", "config.bad_value"},
		"bad duration":        {map[string]any{"server.shutdown_timeout": "soon"}, "server.shutdown_timeout", "config.bad_value"},
		"list of numbers":     {map[string]any{"server.fs_roots": []any{1}}, "server.fs_roots", "config.bad_value"},
		"invalid as a whole":  {map[string]any{"log.level": "loud"}, "", "config.invalid"},
		"relative fs root":    {map[string]any{"server.fs_roots": []any{"relative"}}, "", "config.invalid"},
		"bad timeout":         {map[string]any{"server.shutdown_timeout": "-5s"}, "", "config.invalid"},
	} {
		err := cfg.Patch(tc.changes)
		var pe *PatchError
		if !errors.As(err, &pe) || pe.Code != tc.code || pe.Key != tc.key {
			t.Errorf("%s: err = %v, want code %q key %q", name, err, tc.code, tc.key)
		}
		if data, _ := os.ReadFile(path); string(data) != original {
			t.Errorf("%s: a refused patch changed the file:\n%s", name, data)
		}
	}
}

func TestDescribeReportsAnInvalidFile(t *testing.T) {
	cfg, path := loadWithFile(t, "log:\n  level: debug\n", nil)
	if err := os.WriteFile(path, []byte("log:\n  level: loud\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	v, err := cfg.Describe()
	if err != nil {
		t.Fatal(err)
	}
	if v.FileError == "" || v.RestartPending {
		t.Errorf("view = %+v", v)
	}
}

func TestSecretsAreRedacted(t *testing.T) {
	secretKeys["server.address"] = true
	t.Cleanup(func() { delete(secretKeys, "server.address") })
	cfg, _ := loadWithFile(t, "", nil)
	v, err := cfg.Describe()
	if err != nil {
		t.Fatal(err)
	}
	if e := entry(t, v, "server.address"); !e.Secret || e.Value != "***" || e.Default != "***" {
		t.Errorf("secret entry = %+v", e)
	}
}

func TestPatchCannotWriteTheWebSignIn(t *testing.T) {
	cfg, path := loadWithFile(t, "log:\n  level: debug\n", nil)
	for _, key := range []string{"server.web_auth.username", "server.web_auth.password_hash"} {
		err := cfg.Patch(map[string]any{key: "x"})
		var pe *PatchError
		if !errors.As(err, &pe) || pe.Code != "config.read_only" || pe.Key != key {
			t.Fatalf("%s: err = %v, want config.read_only", key, err)
		}
		if !strings.Contains(pe.Message, "dlm web password set") {
			t.Errorf("%s: message %q does not say what to do instead", key, pe.Message)
		}
	}
	if data, _ := os.ReadFile(path); string(data) != "log:\n  level: debug\n" {
		t.Errorf("a refused patch changed the file:\n%s", data)
	}
}

func TestSetWebAuthStoresTheSignInAndHidesTheHash(t *testing.T) {
	cfg, path := loadWithFile(t, "log:\n  level: debug\n", nil)
	if err := cfg.SetWebAuth("admin", testHash()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "level: debug") || !strings.Contains(string(data), "username: admin") {
		t.Errorf("file = %q; other keys must be kept and the username written", data)
	}
	// File modes mean nothing on Windows.
	if fi, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0) {
		t.Errorf("config file mode = %v, %v; the hash must not be readable by others", fi.Mode(), err)
	}

	// A fresh start reads it back.
	reloaded, err := Load(LoadOptions{ConfigFile: path, Environ: environ("DLM_HOME=" + filepath.Dir(filepath.Dir(path)))})
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.Server.WebAuth.Set() || reloaded.Server.WebAuth.Username != "admin" || reloaded.Server.WebAuth.PasswordHash != testHash() {
		t.Errorf("reloaded sign-in = %+v", reloaded.Server.WebAuth)
	}

	// The sign-in is applied at once, so the view shows it as current and asks for
	// no restart; the hash stays hidden.
	v, err := cfg.Describe()
	if err != nil {
		t.Fatal(err)
	}
	hash := entry(t, v, "server.web_auth.password_hash")
	if !hash.Secret || !hash.ReadOnly || hash.Value != "***" || hash.Pending != nil || hash.RestartRequired {
		t.Errorf("hash entry = %+v, want a secret, read-only, current (\"***\"), no restart", hash)
	}
	user := entry(t, v, "server.web_auth.username")
	if user.Value != "admin" || user.Pending != nil || user.RestartRequired {
		t.Errorf("username entry = %+v, want current \"admin\", no restart", user)
	}
	if v.RestartPending {
		t.Error("setting the password asked for a restart, which it does not need")
	}
	if strings.Contains(fmt.Sprint(user.Value, user.Pending), "$argon2") {
		t.Error("the username entry leaked the hash")
	}
}

func TestSetWebAuthRefusesWhatIsNotAHash(t *testing.T) {
	cfg, path := loadWithFile(t, "log:\n  level: debug\n", nil)
	for name, tc := range map[string]struct{ user, hash string }{
		"plain password": {"admin", "hunter2hunter2"},
		"no username":    {"", testHash()},
		"bad username":   {" admin", testHash()},
	} {
		err := cfg.SetWebAuth(tc.user, tc.hash)
		var pe *PatchError
		if !errors.As(err, &pe) || pe.Code != "config.invalid" {
			t.Errorf("%s: err = %v, want config.invalid", name, err)
		}
	}
	if data, _ := os.ReadFile(path); string(data) != "log:\n  level: debug\n" {
		t.Errorf("a refused write changed the file:\n%s", data)
	}
}

func TestClearWebAuth(t *testing.T) {
	cfg, path := loadWithFile(t, "", nil)
	if err := cfg.SetWebAuth("admin", testHash()); err != nil {
		t.Fatal(err)
	}
	if err := cfg.ClearWebAuth(); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), "password_hash") || strings.Contains(string(data), "admin") {
		t.Errorf("file still holds the sign-in:\n%s", data)
	}
	// Clearing what is not there is not an error.
	if err := cfg.ClearWebAuth(); err != nil {
		t.Errorf("second clear: %v", err)
	}
}

// Remote use with the bearer token must work whether or not a web password is
// set, so neither binding remotely nor clearing the password is refused. The
// password gates the browser UI only (see the api package).
func TestRemoteBindDoesNotNeedAPassword(t *testing.T) {
	cfg, path := loadWithFile(t, "", nil)
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "c.pem"), filepath.Join(dir, "k.pem")
	for _, f := range []string{certFile, keyFile} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	remote := map[string]any{
		"server.address": "0.0.0.0:17171", "server.allow_remote": true,
		"server.tls_cert": certFile, "server.tls_key": keyFile,
	}
	if err := cfg.Patch(remote); err != nil {
		t.Fatalf("remote without a password: %v", err)
	}
	if err := cfg.SetWebAuth("admin", testHash()); err != nil {
		t.Fatal(err)
	}
	if err := cfg.ClearWebAuth(); err != nil {
		t.Fatalf("clearing the password while remote: %v", err)
	}
	if data, _ := os.ReadFile(path); strings.Contains(string(data), "password_hash") || !strings.Contains(string(data), "allow_remote: true") {
		t.Errorf("file = %q, want the remote keys kept and the password gone", data)
	}
}
