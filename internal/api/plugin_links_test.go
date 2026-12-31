package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	apiclient "github.com/sabadia/dlm-server/internal/client"
)

func TestPluginLinkLists(t *testing.T) {
	f := newOpsFixture(t)
	dir := t.TempDir()
	for file, content := range map[string]string{
		"manifest.json": `{"name":"many","version":"1","hooks":{"resolve":{"match":["http://pages.invalid/*"]}}}`,
		"index.js": `dlm.on("resolve", function (ctx) {
			if (ctx.url.indexOf("broken") > 0) return {error: "the page has no player"};
			return {title: "Set", links: [{url: "http://127.0.0.1:1/a.bin", name: "a.bin"}, {url: "http://127.0.0.1:1/b.bin"}]};
		});`,
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f.call(t, http.MethodPost, "/v1/plugins", `{"source":`+jsonString(dir)+`}`, http.StatusCreated, nil)

	var found apiclient.ResolveResult
	f.call(t, http.MethodPost, "/v1/resolve", `{"url":"http://pages.invalid/p"}`, http.StatusOK, &found)
	if found.Name != "Set" || len(found.Links) != 2 || found.Links[0].Name != "a.bin" {
		t.Fatalf("lookup = %+v", found)
	}

	for body, code := range map[string]string{
		`{"url":"http://pages.invalid/p","paused":true}`:      "plugin.multiple_links",
		`{"url":"http://pages.invalid/broken","paused":true}`: "plugin.resolve_failed",
	} {
		w := do(t, f.s, request{method: http.MethodPost, path: "/v1/tasks", headers: bearer(testToken), body: body})
		if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), code) {
			t.Errorf("%s = %d %s", code, w.Code, w.Body)
		}
	}

	// Every file of a list can be added: none counts as a copy of another.
	for _, l := range found.Links {
		raw, err := json.Marshal(l.Source)
		if err != nil {
			t.Fatal(err)
		}
		body := `{"paused":true,"source":` + string(raw) + `}`
		f.call(t, http.MethodPost, "/v1/tasks", body, http.StatusCreated, nil)
	}
}
