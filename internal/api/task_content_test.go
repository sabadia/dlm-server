package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sabadia/dlm-server/internal/domain"
)

// addFinished stores a task in the given status whose output is name in dir.
func (f *opsFixture) addFinished(t *testing.T, id, name string, status domain.TaskStatus) *domain.Task {
	t.Helper()
	task, err := domain.NewTask(id, time.Now(), domain.NewTaskParams{Source: domain.Source{CurrentURL: "https://site.test/" + id}})
	if err != nil {
		t.Fatal(err)
	}
	task.Status, task.Dir, task.Name = status, f.dir, name
	if err := f.store.Tasks().Create(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	return task
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *opsFixture) get(t *testing.T, path string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	h := bearer(testToken)
	for k, v := range headers {
		h[k] = v
	}
	return do(t, f.s, request{method: http.MethodGet, path: path, headers: h})
}

func TestDownloadTaskFile(t *testing.T) {
	f := newOpsFixture(t)
	const body = "0123456789abcdefghij"
	writeFile(t, filepath.Join(f.dir, "movie.mkv"), body)
	f.addFinished(t, "t1", "movie.mkv", domain.StatusCompleted)

	w := f.get(t, "/v1/tasks/t1/content", nil)
	if w.Code != http.StatusOK || w.Body.String() != body {
		t.Fatalf("status %d, body %q", w.Code, w.Body)
	}
	for k, want := range map[string]string{
		"Content-Type":            "application/octet-stream",
		"Content-Disposition":     `attachment; filename=movie.mkv`,
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": "sandbox",
		"Accept-Ranges":           "bytes",
	} {
		if got := w.Header().Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if w.Header().Get("Last-Modified") == "" {
		t.Error("no Last-Modified, so a resumed download cannot tell the file changed")
	}

	// Resuming: a byte range.
	w = f.get(t, "/v1/tasks/t1/content", map[string]string{"Range": "bytes=10-14"})
	if w.Code != http.StatusPartialContent || w.Body.String() != "abcde" || w.Header().Get("Content-Range") != "bytes 10-14/20" {
		t.Errorf("range: status %d, body %q, Content-Range %q", w.Code, w.Body, w.Header().Get("Content-Range"))
	}
	w = f.get(t, "/v1/tasks/t1/content", map[string]string{"Range": "bytes=15-"})
	if w.Code != http.StatusPartialContent || w.Body.String() != "fghij" {
		t.Errorf("open range: status %d, body %q", w.Code, w.Body)
	}
	w = f.get(t, "/v1/tasks/t1/content", map[string]string{"Range": "bytes=500-600"})
	if w.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Errorf("range past the end: status %d, want 416", w.Code)
	}
	// An If-Range that no longer matches gives the whole file.
	w = f.get(t, "/v1/tasks/t1/content", map[string]string{"Range": "bytes=10-14", "If-Range": "Mon, 02 Jan 2006 15:04:05 GMT"})
	if w.Code != http.StatusOK || w.Body.String() != body {
		t.Errorf("stale If-Range: status %d, body %q", w.Code, w.Body)
	}
	// HEAD tells the size without the body.
	hw := do(t, f.s, request{method: http.MethodHead, path: "/v1/tasks/t1/content", headers: bearer(testToken)})
	if hw.Code != http.StatusOK || hw.Body.Len() != 0 || hw.Header().Get("Content-Length") != "20" {
		t.Errorf("HEAD: status %d, %d body bytes, Content-Length %q", hw.Code, hw.Body.Len(), hw.Header().Get("Content-Length"))
	}
}

// This origin also serves the web UI and its session, so a downloaded page must
// be saved, never shown.
func TestDownloadedFilesAreNeverRenderedByTheBrowser(t *testing.T) {
	f := newOpsFixture(t)
	for i, name := range []string{"page.html", "image.svg", "app.js", "doc.xhtml", "x.pdf"} {
		writeFile(t, filepath.Join(f.dir, name), "<script>alert(document.cookie)</script>")
		id := "x" + string(rune('a'+i))
		f.addFinished(t, id, name, domain.StatusCompleted)
		w := f.get(t, "/v1/tasks/"+id+"/content", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d", name, w.Code)
		}
		if w.Header().Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") ||
			w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Content-Security-Policy") != "sandbox" {
			t.Errorf("%s: headers %v", name, w.Header())
		}
	}
}

func TestDownloadNamesAreEncoded(t *testing.T) {
	f := newOpsFixture(t)
	names := []string{"Äpfel 日本.txt", "semi;colon.bin"}
	if runtime.GOOS != "windows" {
		// A quote is not allowed in a Windows file name.
		names = append(names, `say "hi".txt`)
	}
	for i, name := range names {
		writeFile(t, filepath.Join(f.dir, name), "x")
		id := "n" + string(rune('a'+i))
		f.addFinished(t, id, name, domain.StatusCompleted)
		w := f.get(t, "/v1/tasks/"+id+"/content", nil)
		cd := w.Header().Get("Content-Disposition")
		if w.Code != http.StatusOK || !strings.HasPrefix(cd, "attachment;") || strings.ContainsAny(cd, "\r\n") {
			t.Errorf("%q: status %d, Content-Disposition %q", name, w.Code, cd)
		}
		if strings.ContainsAny(name, "Ä日") && !strings.Contains(cd, "filename*=utf-8''") {
			t.Errorf("%q: non-ASCII name not encoded: %q", name, cd)
		}
	}
}

func TestDownloadNeedsACompletedTaskWithAFileOnDisk(t *testing.T) {
	f := newOpsFixture(t)
	writeFile(t, filepath.Join(f.dir, "part.bin"), "half")
	for _, st := range []domain.TaskStatus{domain.StatusQueued, domain.StatusRunning, domain.StatusPaused, domain.StatusPostprocessing, domain.StatusError} {
		id := "s-" + string(st)
		f.addFinished(t, id, "part.bin", st)
		p := decodeProblem(t, f.get(t, "/v1/tasks/"+id+"/content", nil), http.StatusConflict)
		if !strings.Contains(p.Detail, "completed") {
			t.Errorf("%s: detail %q", st, p.Detail)
		}
	}
	if w := f.get(t, "/v1/tasks/s-running/content", nil); !strings.Contains(w.Body.String(), "task.not_completed") {
		t.Errorf("body %s lacks the code task.not_completed", w.Body)
	}
	f.addFinished(t, "gone", "deleted.bin", domain.StatusCompleted)
	w := f.get(t, "/v1/tasks/gone/content", nil)
	assertProblem(t, w, http.StatusNotFound)
	if !strings.Contains(w.Body.String(), "task.file_missing") {
		t.Errorf("body %s lacks task.file_missing", w.Body)
	}
	assertProblem(t, f.get(t, "/v1/tasks/nope/content", nil), http.StatusNotFound)
}

func TestDownloadAFileOfAFolderTask(t *testing.T) {
	f := newOpsFixture(t)
	writeFile(t, filepath.Join(f.dir, "pack", "sub", "b.txt"), "bee")
	writeFile(t, filepath.Join(f.dir, "pack", "c.txt"), "sea")
	task := f.addFinished(t, "pack", "pack", domain.StatusCompleted)
	task.Resource = &domain.Resource{Name: "pack", Size: 6, Files: []domain.File{
		{Index: 0, Path: "sub", Name: "b.txt", Size: 3, Selected: true},
		{Index: 1, Name: "c.txt", Size: 3, Selected: true},
	}}
	if err := f.store.Tasks().Update(t.Context(), task); err != nil {
		t.Fatal(err)
	}

	for path, want := range map[string]string{"/v1/tasks/pack/content?file=0": "bee", "/v1/tasks/pack/content?file=1": "sea"} {
		if w := f.get(t, path, nil); w.Code != http.StatusOK || w.Body.String() != want {
			t.Errorf("GET %s: status %d, body %q, want %q", path, w.Code, w.Body, want)
		}
	}
	if cd := f.get(t, "/v1/tasks/pack/content?file=0", nil).Header().Get("Content-Disposition"); !strings.Contains(cd, "b.txt") {
		t.Errorf("Content-Disposition %q should name the file, not the folder", cd)
	}
	w := f.get(t, "/v1/tasks/pack/content", nil)
	assertProblem(t, w, http.StatusUnprocessableEntity)
	if !strings.Contains(w.Body.String(), "task.file_required") {
		t.Errorf("body %s lacks task.file_required", w.Body)
	}
	w = f.get(t, "/v1/tasks/pack/content?file=9", nil)
	assertProblem(t, w, http.StatusUnprocessableEntity)
	if !strings.Contains(w.Body.String(), "task.unknown_file") {
		t.Errorf("body %s lacks task.unknown_file", w.Body)
	}
	assertProblem(t, f.get(t, "/v1/tasks/pack/content?file=-2", nil), http.StatusUnprocessableEntity)
	assertProblem(t, f.get(t, "/v1/tasks/pack/content?file=-1", nil), http.StatusUnprocessableEntity) // -1 is "not given"

	// A folder with one listed file needs no index.
	task.Resource.Files = task.Resource.Files[1:]
	if err := f.store.Tasks().Update(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	if w := f.get(t, "/v1/tasks/pack/content", nil); w.Code != http.StatusOK || w.Body.String() != "sea" {
		t.Errorf("one-file folder: status %d, body %q", w.Code, w.Body)
	}
}

func TestDownloadOfASingleFileTaskRefusesAFileIndex(t *testing.T) {
	f := newOpsFixture(t)
	writeFile(t, filepath.Join(f.dir, "one.bin"), "1")
	f.addFinished(t, "one", "one.bin", domain.StatusCompleted)
	if w := f.get(t, "/v1/tasks/one/content?file=0", nil); w.Code != http.StatusOK {
		t.Errorf("file=0: status %d", w.Code)
	}
	assertProblem(t, f.get(t, "/v1/tasks/one/content?file=1", nil), http.StatusUnprocessableEntity)
}

// A link planted in the download directory must not lead the endpoint to a file
// elsewhere on the machine.
func TestDownloadDoesNotFollowLinksOutOfTheTask(t *testing.T) {
	f := newOpsFixture(t)
	outside := filepath.Join(t.TempDir(), "secret.txt")
	writeFile(t, outside, "top secret")
	if err := os.Symlink(outside, filepath.Join(f.dir, "link.bin")); err != nil {
		t.Skipf("cannot make symlinks here: %v", err)
	}
	f.addFinished(t, "link", "link.bin", domain.StatusCompleted)
	w := f.get(t, "/v1/tasks/link/content", nil)
	assertProblem(t, w, http.StatusNotFound)
	if strings.Contains(w.Body.String(), "top secret") {
		t.Fatal("the endpoint followed a link out of the download directory")
	}

	// The same for a folder task whose subfolder is a link.
	writeFile(t, filepath.Join(f.dir, "pack", "ok.txt"), "fine")
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(f.dir, "pack", "evil")); err != nil {
		t.Skipf("cannot make symlinks here: %v", err)
	}
	task := f.addFinished(t, "pack", "pack", domain.StatusCompleted)
	task.Resource = &domain.Resource{Name: "pack", Size: 1, Files: []domain.File{
		{Index: 0, Name: "ok.txt", Size: 4, Selected: true},
		{Index: 1, Path: "evil", Name: "secret.txt", Size: 10, Selected: true},
		{Index: 2, Path: "../..", Name: "secret.txt", Size: 10, Selected: true},
	}}
	if err := f.store.Tasks().Update(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	if w := f.get(t, "/v1/tasks/pack/content?file=0", nil); w.Code != http.StatusOK || w.Body.String() != "fine" {
		t.Errorf("a file inside the folder: status %d, body %q", w.Code, w.Body)
	}
	for _, idx := range []string{"1", "2"} {
		w := f.get(t, "/v1/tasks/pack/content?file="+idx, nil)
		if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "top secret") {
			t.Errorf("file %s: status %d, body %q", idx, w.Code, w.Body)
		}
	}
}

func TestDownloadAccess(t *testing.T) {
	f := newOpsFixture(t)
	writeFile(t, filepath.Join(f.dir, "a.bin"), "abc")
	f.addFinished(t, "a", "a.bin", domain.StatusCompleted)

	assertProblem(t, do(t, f.s, request{method: http.MethodGet, path: "/v1/tasks/a/content"}), http.StatusUnauthorized)

	// A read-only token sees what downloads are, not the files themselves.
	var made CreatedToken
	f.call(t, http.MethodPost, "/v1/auth/tokens", `{"name":"dash","scope":"read"}`, http.StatusCreated, &made)
	w := do(t, f.s, request{method: http.MethodGet, path: "/v1/tasks/a/content", headers: bearer(made.Token)})
	assertProblem(t, w, http.StatusForbidden)
	if !strings.Contains(w.Body.String(), "auth.read_only") {
		t.Errorf("body %s lacks auth.read_only", w.Body)
	}
	if w := do(t, f.s, request{method: http.MethodGet, path: "/v1/tasks/a", headers: bearer(made.Token)}); w.Code != http.StatusOK {
		t.Errorf("a read-only token reading the task itself: status %d", w.Code)
	}
	// A browser-extension token hands downloads over; it does not take files out.
	if extensionAllowed(http.MethodGet, "/v1/tasks/a/content") {
		t.Error("an extension token may download task files")
	}
}
