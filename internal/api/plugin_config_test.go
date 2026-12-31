package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sabadia/dlm-server/internal/auth"
	"github.com/sabadia/dlm-server/internal/domain"
)

func TestPluginSettingsOperations(t *testing.T) {
	f := newOpsFixture(t)
	dir := t.TempDir()
	for file, content := range map[string]string{
		"manifest.json": `{"name":"cfg","version":"1","hooks":{"resolve":{}},"config":{"fields":[{"key":"token","type":"string","label":"Token"}]}}`,
		"index.js":      goodScript,
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var p domain.Plugin
	f.call(t, http.MethodPost, "/v1/plugins", `{"source":`+jsonString(dir)+`,"disabled":true}`, http.StatusCreated, &p)
	if !p.Configurable {
		t.Fatalf("plugin = %+v", p)
	}
	var c domain.PluginConfig
	f.call(t, http.MethodPut, "/v1/plugins/cfg/config", `{"values":{"token":"s3cret"}}`, http.StatusOK, &c)
	f.call(t, http.MethodGet, "/v1/plugins/cfg/config", "", http.StatusOK, &c)
	if c.Values["token"] != "s3cret" || len(c.Declared.Fields) != 1 || c.Declared.Fields[0].Key != "token" || c.Declared.Fields[0].Label != "Token" {
		t.Fatalf("settings = %+v", c)
	}
	f.call(t, http.MethodPut, "/v1/plugins/cfg/config", `{"values":{"nope":1}}`, http.StatusUnprocessableEntity, nil)
	f.call(t, http.MethodGet, "/v1/plugins/nope/config", "", http.StatusNotFound, nil)

	read, _, err := f.s.tokens.Create(t.Context(), "dash", auth.ScopeRead)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []map[string]string{bearer(read), extensionToken(t, f)} {
		for _, method := range []string{http.MethodGet, http.MethodPut} {
			w := do(t, f.s, request{method: method, path: "/v1/plugins/cfg/config", headers: h, body: `{"values":{}}`})
			if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "s3cret") {
				t.Errorf("%s with a restricted token = %d %s", method, w.Code, w.Body)
			}
		}
	}
}

// Every response may carry $schema, and generated clients drop the "$": a
// property named schema beside it does not compile there.
func TestNoResponseHasASchemaProperty(t *testing.T) {
	raw, err := json.Marshal(newTestServer(t).API().OpenAPI())
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]any `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for name, s := range doc.Components.Schemas {
		if _, ok := s.Properties["schema"]; ok && s.Properties["$schema"] != nil {
			t.Errorf("%s has both schema and $schema", name)
		}
	}
}
