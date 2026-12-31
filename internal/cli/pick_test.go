package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sabadia/dlm-server/internal/client"
)

func TestParsePick(t *testing.T) {
	for in, want := range map[string][]int{"1": {0}, "3,1": {0, 2}, "2-4": {1, 2, 3}, "all": {0, 1, 2, 3}, "1 , 1-2": {0, 1}} {
		if got, err := parsePick(in, 4); err != nil || !slices.Equal(got, want) {
			t.Errorf("%q = %v %v, want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "0", "5", "2-1", "1,x", "-1", "1-"} {
		if got, err := parsePick(in, 4); err == nil {
			t.Errorf("%q was accepted: %v", in, got)
		}
	}
}

func TestAddPicksFilesOfAPage(t *testing.T) {
	e := newE2E(t)
	dir := t.TempDir()
	for file, content := range map[string]string{
		"manifest.json": `{"name":"many","version":"1","hooks":{"resolve":{"match":["http://pages.invalid/*"]}}}`,
		"index.js": `dlm.on("resolve", function () {
			return {links: [{url: "http://127.0.0.1:1/a.bin", name: "a\u001b[2J.bin"}, {url: "http://127.0.0.1:1/b.bin", name: "b.bin"}, {url: "http://127.0.0.1:1/c.bin"}]};
		});`,
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dlm := func(args ...string) result { return e.run(t, "", args...) }
	if r := dlm("plugin", "install", dir); r.code != ExitOK {
		t.Fatalf("install: %d %s", r.code, r.stderr)
	}

	// Without a terminal or --pick: the list, and nothing added.
	r := dlm("task", "add", "http://pages.invalid/p", "--paused")
	if r.code == ExitOK || !strings.Contains(r.stderr, "b.bin") || !strings.Contains(r.stderr, "--pick") || strings.Contains(r.stderr, "\x1b") {
		t.Errorf("no choice: %d %q", r.code, r.stderr)
	}

	r = dlm("task", "add", "http://pages.invalid/p", "--paused", "--pick", "2-3", "-o", "json")
	if r.code != ExitOK {
		t.Fatalf("pick: %d %s", r.code, r.stderr)
	}
	var items []client.BatchItem
	if err := json.Unmarshal([]byte(r.stdout), &items); err != nil || len(items) != 2 ||
		items[0].Task.Source.CurrentURL != "http://127.0.0.1:1/b.bin" || items[0].Task.Name != "b.bin" || items[1].Task.Source.CurrentURL != "http://127.0.0.1:1/c.bin" {
		t.Fatalf("items = %s, %v", r.stdout, err)
	}

	// A plugin that wants every file is not asked about; --pick still wins.
	if err := os.WriteFile(filepath.Join(dir, "index.js"), []byte(`dlm.on("resolve", function () {
		return {addAll: true, links: [{url: "http://127.0.0.1:1/d.bin"}, {url: "http://127.0.0.1:1/e.bin"}]};
	});`), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := dlm("plugin", "install", dir, "--replace"); r.code != ExitOK {
		t.Fatalf("replace: %d %s", r.code, r.stderr)
	}
	r = dlm("task", "add", "http://pages.invalid/q", "--paused", "-o", "json")
	if err := json.Unmarshal([]byte(r.stdout), &items); err != nil || r.code != ExitOK || len(items) != 2 {
		t.Fatalf("add all: %d %s %s", r.code, r.stdout, r.stderr)
	}
	r = dlm("task", "add", "http://pages.invalid/q", "--paused", "--allow-duplicate", "--pick", "2", "-o", "json")
	if err := json.Unmarshal([]byte(r.stdout), &items); err != nil || r.code != ExitOK || len(items) != 1 {
		t.Fatalf("pick wins: %d %s %s", r.code, r.stdout, r.stderr)
	}
}
