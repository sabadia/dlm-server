//go:build browser

package browser

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sabadia/dlm-server/internal/callctx"
	"github.com/sabadia/dlm-server/internal/domain"
)

func TestEvaluate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a.bin":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte("x"))
		case "/never":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<title>n</title><img src="/hang">`))
		case "/hang":
			<-r.Context().Done()
		default:
			w.Header().Set("Content-Type", "text/html")
			http.SetCookie(w, &http.Cookie{Name: "seen", Value: "yes"})
			_, _ = w.Write([]byte(`<a class="d" href="/one.bin">1</a><script>
				alert("blocking");
				var videoList = [{src: "/v1.mp4"}];
				setTimeout(() => document.body.insertAdjacentHTML("beforeend", '<a class="late" href="two.bin">2</a>'), 300);
			</script>`))
		}
	}))
	t.Cleanup(srv.Close)
	store := &memStore{}
	r := testResolver(t, store, time.Hour, time.Now)
	ctx := timeout(t)
	eval := func(fn, wait string, limit time.Duration, page string) (string, error) {
		out, err := r.Evaluate(ctx, domain.PageScript{URL: srv.URL + page, Function: fn, WaitFor: wait, Timeout: limit})
		return string(out), err
	}

	got, err := eval(`async (ctx) => {
		await ctx.waitFor("a.late");
		return [...document.querySelectorAll("a")].map((a) => a.href).concat(videoList.map((v) => v.src));
	}; // a trailing comment`, "", 20*time.Second, "/")
	var links []string
	if err != nil || json.Unmarshal([]byte(got), &links) != nil || len(links) != 3 || links[1] != srv.URL+"/two.bin" || links[2] != "/v1.mp4" {
		t.Fatalf("links = %s, %v", got, err)
	}
	if got, err := eval(`() => document.cookie`, "a.late", 20*time.Second, "/"); err != nil || got != `"seen=yes"` {
		t.Errorf("waitFor option and cookie = %s, %v", got, err)
	}
	// A page that never finishes loading is still scraped.
	if got, err := eval(`() => document.title`, "", 6*time.Second, "/never"); err != nil || got != `"n"` {
		t.Errorf("slow page = %s, %v", got, err)
	}
	for name, tc := range map[string]struct {
		fn, code, reason, page string
		limit                  time.Duration
	}{
		"throws":         {`() => { throw new Error("boom") }`, "browser.script_failed", "boom", "/", 20 * time.Second},
		"syntax":         {`() => {`, "browser.script_failed", "SyntaxError", "/", 20 * time.Second},
		"not a function": {`42`, "browser.script_failed", "not a function", "/", 20 * time.Second},
		"too big":        {`() => "x".repeat(2 << 20)`, "browser.script_failed", "1 MiB", "/", 20 * time.Second},
		"never returns":  {`() => new Promise(() => {})`, "browser.script_timeout", "", "/", 5 * time.Second},
		"busy loop":      {`() => { for (;;) {} }`, "browser.script_timeout", "", "/", 5 * time.Second},
		"a file":         {`() => 1`, "browser.not_a_page", "", "/a.bin", 20 * time.Second},
	} {
		start := time.Now()
		_, err := eval(tc.fn, "", tc.limit, tc.page)
		code, params, _ := domain.Describe(err)
		if code != tc.code || !strings.Contains(params["reason"], tc.reason) {
			t.Errorf("%s: %q %v (%v)", name, code, params, err)
		}
		if d := time.Since(start); d > tc.limit+10*time.Second {
			t.Errorf("%s took %s", name, d)
		}
	}
	// The browser still works after a script that never ended.
	if got, err := eval(`() => 1`, "", 20*time.Second, "/"); err != nil || got != "1" {
		t.Errorf("after the timeouts = %s, %v", got, err)
	}
	for name, c := range map[string]callctx.Caller{"browser.local_address": {Restricted: true}, "browser.disabled": {NoBrowser: true}} {
		_, err := r.Evaluate(callctx.With(ctx, c), domain.PageScript{URL: srv.URL + "/", Function: `() => 1`})
		if code, _, _ := domain.Describe(err); code != name {
			t.Errorf("%s: %v", name, err)
		}
	}
}
