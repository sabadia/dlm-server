package plugin

import (
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/sabadia/dlm-server/internal/domain"
)

const configManifest = `{"name":"cfg","version":"1.0.0","hooks":{"resolve":{}},"config":{"fields":[
	{"key":"limit","type":"integer","default":5},
	{"key":"rules","type":"list","fields":[
		{"key":"name","type":"string","required":true},
		{"key":"enabled","type":"boolean","default":true},
		{"key":"patterns","type":"stringList","required":true},
		{"key":"script","type":"code"},
		{"key":"timeout","type":"duration"}]}]}}`

const configScript = `dlm.on("resolve", function () {
	var names = dlm.config.rules.map(function (r) { return r.name; });
	names.push("x");
	return {url: "https://h.example/" + dlm.config.limit + "/" + names.join("-")};
});`

func TestSettings(t *testing.T) {
	f := newFixture(t, nil)
	ctx := t.Context()
	p, err := f.m.Install(ctx, InstallInput{Source: source(t, configManifest, configScript, nil)})
	if err != nil || !p.Configurable {
		t.Fatalf("install = %+v, %v", p, err)
	}
	resolve := func() string {
		got, _ := f.m.Resolve(ctx, domain.Source{CurrentURL: "https://a.example/p"})
		return got.Source.CurrentURL
	}
	if got := resolve(); got != "https://h.example/5/x" {
		t.Errorf("with defaults = %q", got)
	}
	values := map[string]any{"rules": []any{map[string]any{"name": "one", "patterns": []any{"https://a.example/*"}, "timeout": "30s"}}}
	c, err := f.m.SetConfig(ctx, "cfg", values)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"limit": float64(5), "rules": []any{map[string]any{"name": "one", "enabled": true, "patterns": []any{"https://a.example/*"}, "timeout": "30s"}}}
	if diff := cmp.Diff(want, c.Values); diff != "" {
		t.Errorf("values (-want +got):\n%s", diff)
	}
	if got := resolve(); got != "https://h.example/5/one-x" {
		t.Errorf("after saving = %q", got)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(f.m.configFile("cfg"))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("file = %v, %v", info, err)
		}
	}

	rule := func(extra map[string]any) map[string]any {
		r := map[string]any{"name": "n", "patterns": []any{"p"}}
		for k, v := range extra {
			r[k] = v
		}
		return map[string]any{"rules": []any{r}}
	}
	for name, tc := range map[string]struct {
		values map[string]any
		path   string
	}{
		"unknown key":      {map[string]any{"other": 1}, "other"},
		"unknown item key": {rule(map[string]any{"other": 1}), "rules.0.other"},
		"wrong type":       {map[string]any{"limit": "5"}, "limit"},
		"fraction":         {map[string]any{"limit": 1.5}, "limit"},
		"missing":          {map[string]any{"rules": []any{map[string]any{"name": "n"}}}, "rules.0.patterns"},
		"empty required":   {rule(map[string]any{"name": " "}), "rules.0.name"},
		"bad duration":     {rule(map[string]any{"timeout": "soon"}), "rules.0.timeout"},
		"item not object":  {map[string]any{"rules": []any{"x"}}, "rules.0"},
		"blank entry":      {rule(map[string]any{"patterns": []any{""}}), "rules.0.patterns"},
		"code too long":    {rule(map[string]any{"script": strings.Repeat("a", maxConfigCode+1)}), "rules.0.script"},
	} {
		_, err := f.m.SetConfig(ctx, "cfg", tc.values)
		code, params, _ := domain.Describe(err)
		if !errors.Is(err, domain.ErrInvalidArgument) || code != "plugin.config_invalid" || params["path"] != tc.path {
			t.Errorf("%s: %v %v (%v)", name, code, params, err)
		}
	}
	if got := resolve(); got != "https://h.example/5/one-x" {
		t.Errorf("a refused save changed the settings: %q", got)
	}

	// An upgrade with another schema keeps what still fits and still starts.
	v2 := `{"name":"cfg","version":"2.0.0","hooks":{"resolve":{}},"config":{"fields":[{"key":"limit","type":"string","default":"z"},{"key":"rules","type":"list","fields":[{"key":"name","type":"string"}]}]}}`
	if _, err := f.m.Install(ctx, InstallInput{Source: source(t, v2, configScript, nil), Replace: true}); err != nil {
		t.Fatal(err)
	}
	if got := resolve(); got != "https://h.example/z/one-x" {
		t.Errorf("after upgrade = %q", got)
	}

	if err := f.m.Uninstall(ctx, "cfg"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.m.configFile("cfg")); !os.IsNotExist(err) {
		t.Errorf("settings stayed after uninstall: %v", err)
	}
}

func TestSchemaRefusals(t *testing.T) {
	for name, fields := range map[string]string{
		"no fields":       ``,
		"bad key":         `{"key":"1a","type":"string"}`,
		"reserved":        `{"key":"__proto__","type":"string"}`,
		"twice":           `{"key":"a","type":"string"},{"key":"a","type":"string"}`,
		"unknown type":    `{"key":"a","type":"map"}`,
		"nested list":     `{"key":"a","type":"list","fields":[{"key":"b","type":"list"}]}`,
		"empty list":      `{"key":"a","type":"list"}`,
		"fields on text":  `{"key":"a","type":"string","fields":[{"key":"b","type":"string"}]}`,
		"wrong default":   `{"key":"a","type":"boolean","default":"yes"}`,
		"default of list": `{"key":"a","type":"list","default":[],"fields":[{"key":"b","type":"string"}]}`,
	} {
		_, err := ParseManifest([]byte(`{"name":"x","version":"1","hooks":{"resolve":{}},"config":{"fields":[` + fields + `]}}`))
		if !errors.Is(err, domain.ErrInvalidArgument) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
