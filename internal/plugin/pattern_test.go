package plugin

import (
	"testing"
	"time"

	"github.com/sabadia/dlm-server/internal/domain"
)

func TestUserPatterns(t *testing.T) {
	for _, tc := range []struct {
		pattern, url string
		want         bool
	}{
		{"https://en.site.cc/*", "https://en.site.cc/abc", true},
		{"https://en.site.cc/*", "https://en.site.cc", true},
		{"https://en.site.cc/*", "https://fr.site.cc/abc", false},
		{"https://en.site.cc/*", "http://en.site.cc/abc", false},
		{"https://*.site.cc/*", "https://en.site.cc/abc", true},
		{"https://*.site.cc/*", "https://a.b.site.cc/abc", true},
		{"https://*.site.cc/*", "https://site.cc/abc", false},
		{"https://*.site.cc/*", "https://evil.test/x.site.cc/", false},
		{"https://*.site.cc/*", "https://evil.test/?u=.site.cc/", false},
		{"https://*.site.cc/*", "https://evil.test#.site.cc/", false},
		{"https://*.site.cc/*", `https://evil.test\.site.cc/`, false},
		{"https://*.site.cc/*", "https://en.site.cc@evil.test/", false},
		{"https://*.site.cc/*", "https://user:pw@en.site.cc/a", true},
		{"https://en.site.cc/aw1", "https://en.site.cc/aw1", true},
		{"https://en.site.cc/aw1", "https://en.site.cc/aw1/", true},
		{"https://en.site.cc/aw1/", "https://en.site.cc/aw1", true},
		{"https://en.site.cc/aw1", "https://en.site.cc/aw1#t=3", true},
		{"https://en.site.cc/aw1", "https://EN.site.cc:443/AW1", true},
		{"https://en.site.cc/aw1", "https://en.site.cc/aw12", false},
		{"https://en.site.cc/aw1", "https://en.site.cc:8443/aw1", false},
		{"https://en.site.cc/v?id=*", "https://en.site.cc/v?id=7", true},
		{"en.site.cc/*", "http://en.site.cc/a", true},
		{"en.site.cc/*", "ftp://en.site.cc/a", false},
		{"*", "https://anything.test/a?b", true},
		{"*", "magnet:?xt=urn:btih:abc", false},
		{"", "https://en.site.cc/", false},
	} {
		p, ok := parsePattern(tc.pattern)
		if got := ok && p.matches(tc.url); got != tc.want {
			t.Errorf("%q matches %q = %v, want %v", tc.pattern, tc.url, got, tc.want)
		}
	}
}

const matchManifest = `{"name":"m","version":"1","timeout":"10s","hooks":{"resolve":{"matchConfig":"rules.patterns"},"refresh":{"matchConfig":"rules.patterns"}},
	"config":{"fields":[{"key":"rules","type":"list","fields":[{"key":"enabled","type":"boolean","default":true},{"key":"patterns","type":"stringList"}]}]}}`

func TestPatternsFromSettings(t *testing.T) {
	f := newFixture(t, nil)
	ctx := t.Context()
	script := `dlm.on("resolve", function (ctx) { return {url: "https://cdn.test/f"}; });
		dlm.on("refresh", function () { return {url: "https://cdn.test/new"}; });`
	if _, err := f.m.Install(ctx, InstallInput{Source: source(t, matchManifest, script, nil)}); err != nil {
		t.Fatal(err)
	}
	handled := func(url string) bool {
		_, _, ok := f.m.Resolve(ctx, domain.Source{CurrentURL: url})
		return ok
	}
	if handled("https://on.test/a") {
		t.Error("with no rules the plugin must match nothing")
	}
	rules := map[string]any{"rules": []any{
		map[string]any{"patterns": []any{"https://on.test/*"}},
		map[string]any{"enabled": false, "patterns": []any{"https://off.test/*"}},
	}}
	if _, err := f.m.SetConfig(ctx, "m", rules); err != nil {
		t.Fatal(err)
	}
	if !handled("https://on.test/a") || handled("https://off.test/a") || handled("https://other.test/a") {
		t.Error("wrong rules matched")
	}
	// The task's link is a CDN address: the page decides.
	task := &domain.Task{Source: domain.Source{CurrentURL: "https://cdn.test/f", PageURL: "https://on.test/a"}}
	if next, ok, err := f.m.Refresh(ctx, task); err != nil || !ok || next.CurrentURL != "https://cdn.test/new" {
		t.Errorf("refresh = %v %v %v", next.CurrentURL, ok, err)
	}
}

// A link no plugin wants must not wait for a plugin that is busy.
func TestAnUnwantedLinkDoesNotWaitForABusyPlugin(t *testing.T) {
	f := newFixture(t, nil)
	ctx := t.Context()
	script := `dlm.on("resolve", function () { var end = Date.now() + 3000; while (Date.now() < end) {} return null; });
		dlm.on("refresh", function () {});`
	if _, err := f.m.Install(ctx, InstallInput{Source: source(t, matchManifest, script, nil)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.SetConfig(ctx, "m", map[string]any{"rules": []any{map[string]any{"patterns": []any{"https://slow.test/*"}}}}); err != nil {
		t.Fatal(err)
	}
	busy := make(chan struct{})
	go func() {
		defer close(busy)
		f.m.Resolve(ctx, domain.Source{CurrentURL: "https://slow.test/a"})
	}()
	time.Sleep(300 * time.Millisecond) // let the slow call take the plugin's lock
	start := time.Now()
	f.m.Resolve(ctx, domain.Source{CurrentURL: "https://unrelated.test/a"})
	if d := time.Since(start); d > time.Second {
		t.Errorf("an unrelated link waited %s", d)
	}
	<-busy
}
