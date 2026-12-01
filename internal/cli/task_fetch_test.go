package cli

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fetchServer stands in for the daemon's download-task-file operation.
type fetchServer struct {
	*httptest.Server
	lastPath, lastAuth string
}

func newFetchServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) *fetchServer {
	t.Helper()
	fs := &fetchServer{}
	fs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fs.lastPath, fs.lastAuth = r.URL.RequestURI(), r.Header.Get("Authorization")
		handler(w, r)
	}))
	t.Cleanup(fs.Close)
	return fs
}

func serveFile(name, body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
		_, _ = w.Write([]byte(body))
	}
}

func fetch(t *testing.T, srv *fetchServer, args ...string) result {
	t.Helper()
	all := append([]string{"--server", srv.URL, "--token", testToken, "task", "fetch", "t1"}, args...)
	return runCLI(context.Background(), t, "", all...)
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func TestTaskFetchSavesUnderTheDaemonsName(t *testing.T) {
	srv := newFetchServer(t, serveFile("movie.mkv", "film data"))
	dir := t.TempDir()
	r := fetch(t, srv, "--to", dir)
	if r.code != ExitOK {
		t.Fatalf("exit %d, stderr: %s", r.code, r.stderr)
	}
	if got := readFile(t, filepath.Join(dir, "movie.mkv")); got != "film data" {
		t.Errorf("saved %q", got)
	}
	if srv.lastPath != "/v1/tasks/t1/content" || srv.lastAuth != "Bearer "+testToken {
		t.Errorf("request %q with %q", srv.lastPath, srv.lastAuth)
	}
	if got := names(t, dir); len(got) != 1 {
		t.Errorf("directory holds %v; a temporary file was left behind", got)
	}
	if !strings.Contains(r.stdout, "movie.mkv") || !strings.Contains(r.stdout, "9") {
		t.Errorf("stdout %q should say where and how much", r.stdout)
	}
}

func TestTaskFetchSendsTheFileIndex(t *testing.T) {
	srv := newFetchServer(t, serveFile("b.txt", "bee"))
	if r := fetch(t, srv, "--file", "3", "--to", t.TempDir()); r.code != ExitOK {
		t.Fatalf("exit %d, stderr: %s", r.code, r.stderr)
	}
	if srv.lastPath != "/v1/tasks/t1/content?file=3" {
		t.Errorf("request %q", srv.lastPath)
	}
}

func TestTaskFetchToANamedFileAndStdout(t *testing.T) {
	srv := newFetchServer(t, serveFile("movie.mkv", "film data"))
	dir := t.TempDir()
	target := filepath.Join(dir, "mine.bin")
	if r := fetch(t, srv, "--to", target); r.code != ExitOK || readFile(t, target) != "film data" {
		t.Errorf("exit %d, stderr %s", r.code, r.stderr)
	}
	if got := names(t, dir); len(got) != 1 || got[0] != "mine.bin" {
		t.Errorf("directory holds %v", got)
	}
	r := fetch(t, srv, "--to", "-")
	if r.code != ExitOK || r.stdout != "film data" {
		t.Errorf("stdout mode: exit %d, stdout %q", r.code, r.stdout)
	}
}

func TestTaskFetchDoesNotReplaceWithoutForce(t *testing.T) {
	srv := newFetchServer(t, serveFile("movie.mkv", "new"))
	dir := t.TempDir()
	target := filepath.Join(dir, "movie.mkv")
	if err := os.WriteFile(target, []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := fetch(t, srv, "--to", dir)
	if r.code != ExitUsage || !strings.Contains(r.stderr, "--force") {
		t.Errorf("exit %d, stderr %q; want a usage error naming --force", r.code, r.stderr)
	}
	if readFile(t, target) != "precious" || len(names(t, dir)) != 1 {
		t.Errorf("an existing file was touched or a temp file left: %v", names(t, dir))
	}
	if r := fetch(t, srv, "--to", dir, "--force"); r.code != ExitOK || readFile(t, target) != "new" {
		t.Errorf("--force: exit %d, %q", r.code, readFile(t, target))
	}
}

// What the daemon sends as a name is not trusted to hold a directory.
func TestTaskFetchNeverWritesOutsideTheDestination(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "dest")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../escape1.txt", `..\escape2.txt`, "/tmp/abs.txt", "a/b/c.txt"} {
		srv := newFetchServer(t, serveFile(name, "x"))
		if r := fetch(t, srv, "--to", dir); r.code != ExitOK {
			t.Fatalf("%q: exit %d, stderr %s", name, r.code, r.stderr)
		}
	}
	for _, f := range names(t, parent) {
		if f != "dest" {
			t.Errorf("%q was written outside the destination", f)
		}
	}
	for _, want := range []string{"escape1.txt", "escape2.txt", "abs.txt", "c.txt"} {
		if _, err := os.Stat(filepath.Join(dir, want)); err != nil {
			t.Errorf("expected %s inside the destination: %v", want, err)
		}
	}
	// A name that reduces to nothing falls back to one built from the task.
	srv := newFetchServer(t, serveFile("..", "x"))
	if r := fetch(t, srv, "--to", dir); r.code != ExitOK {
		t.Fatalf("exit %d, stderr %s", r.code, r.stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, "download-t1")); err != nil {
		t.Errorf("fallback name: %v", err)
	}
}

func TestTaskFetchFailureLeavesNothingBehind(t *testing.T) {
	dir := t.TempDir()
	problem := newFetchServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"status":409,"title":"Conflict","detail":"task t1 is running: only the files of a completed task can be downloaded","code":"task.not_completed"}`))
	})
	r := fetch(t, problem, "--to", dir)
	if r.code != ExitError || !strings.Contains(r.stderr, "completed") {
		t.Errorf("exit %d, stderr %q", r.code, r.stderr)
	}
	if got := names(t, dir); len(got) != 0 {
		t.Errorf("a failed fetch left %v", got)
	}

	// A connection that breaks half way leaves no file under the real name.
	cut := newFetchServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Disposition", `attachment; filename="big.iso"`)
		w.Header().Set("Content-Length", "1000")
		_, _ = w.Write([]byte("only a little"))
		panic(http.ErrAbortHandler)
	})
	r = fetch(t, cut, "--to", dir)
	if r.code != ExitError {
		t.Errorf("a cut transfer: exit %d, want an error", r.code)
	}
	if got := names(t, dir); len(got) != 0 {
		t.Errorf("a cut transfer left %v; a half file must not look finished", got)
	}
}

func TestSafeBaseName(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"movie.mkv", "movie.mkv"},
		{"../x", "x"},
		{`..\x`, "x"},
		{"/etc/passwd", "passwd"},
		{"a/b/c", "c"},
		{"  spaced.txt ", "spaced.txt"},
		{"", ""},
		{".", ""},
		{"..", ""},
		{"/", ""},
	} {
		if got := safeBaseName(tc.in); got != tc.want {
			t.Errorf("safeBaseName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
