package plugin

import (
	"context"
	"testing"
	"time"

	"github.com/sabadia/dlm-server/internal/domain"
)

type fakePages struct {
	got domain.PageScript
	err error
}

func (f *fakePages) Evaluate(_ context.Context, s domain.PageScript) ([]byte, error) {
	f.got = s
	return []byte(`[{"url":"https://cdn.test/a"}]`), f.err
}

func TestBrowserEvaluate(t *testing.T) {
	pages := &fakePages{}
	f := newFixture(t, nil)
	f.m.opts.Browser = pages
	script := `dlm.on("resolve", function (ctx) {
		try {
			var out = dlm.browser.evaluate(ctx.url, "() => 1", {waitFor: "video", timeout: 600000});
			out.push({url: "https://cdn.test/b"});
			return {url: out[0].url, name: String(out.length)};
		} catch (e) {
			return {url: "https://err.test/" + e.code};
		}
	});`
	ctx := t.Context()
	p, err := f.m.Install(ctx, InstallInput{Source: source(t, `{"name":"b","version":"1","browser":true,"timeout":"20s","hooks":{"resolve":{}}}`, script, nil)})
	if err != nil || !p.Browser {
		t.Fatalf("install = %+v, %v", p, err)
	}
	got, _ := f.m.Resolve(ctx, domain.Source{CurrentURL: "https://site.test/p"})
	if got.Source.CurrentURL != "https://cdn.test/a" || got.Name != "2" {
		t.Errorf("resolved %q %q", got.Source.CurrentURL, got.Name)
	}
	want := domain.PageScript{URL: "https://site.test/p", Function: "() => 1", WaitFor: "video", Timeout: 19 * time.Second}
	if pages.got != want {
		t.Errorf("asked %+v, want %+v (the timeout stays below the plugin's)", pages.got, want)
	}
	pages.err = domain.InvalidArgumentCode("browser.script_failed", nil, "browser: nope")
	if next, _ := f.m.Resolve(ctx, domain.Source{CurrentURL: "https://site.test/p"}); next.Source.CurrentURL != "https://err.test/browser.script_failed" {
		t.Errorf("error = %q", next.Source.CurrentURL)
	}

	// Without the permission the call is refused.
	pages.got = domain.PageScript{}
	if _, err := f.m.Install(ctx, InstallInput{Source: source(t, `{"name":"b","version":"2","hooks":{"resolve":{}}}`, script, nil), Replace: true}); err != nil {
		t.Fatal(err)
	}
	if next, _ := f.m.Resolve(ctx, domain.Source{CurrentURL: "https://site.test/p"}); pages.got.URL != "" || next.Source.CurrentURL == "https://cdn.test/a" {
		t.Errorf("a plugin without the permission reached the browser: %+v", pages.got)
	}
}
