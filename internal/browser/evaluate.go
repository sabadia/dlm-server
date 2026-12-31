package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	cdpbrowser "github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"

	"github.com/sabadia/dlm-server/internal/callctx"
	"github.com/sabadia/dlm-server/internal/domain"
)

// Evaluate limits.
const (
	DefaultEvaluateTimeout = 30 * time.Second
	MaxEvaluateResult      = 1 << 20
)

// evaluateScript runs the user's function and returns its result as JSON. The
// function stands on its own lines, without parentheses, so that a trailing
// semicolon or // comment in it changes nothing.
const evaluateScript = `(async () => {
const sleep = (ms) => new Promise((done) => setTimeout(done, ms));
const waitFor = async (selector, ms = 10000) => {
  const end = Date.now() + ms;
  for (;;) {
    const found = document.querySelector(selector);
    if (found) return found;
    if (Date.now() >= end) throw new Error("waitFor: nothing matches " + selector);
    await sleep(100);
  }
};
const ctx = Object.freeze({ url: %s, waitFor, sleep });
const wanted = %s;
if (wanted) await waitFor(wanted, %d);
const run =
%s
;
if (typeof run !== "function") throw new Error("the script is not a function");
const out = await run(ctx);
const text = JSON.stringify(out === undefined ? null : out);
if (text.length > %d) throw new Error("the result is larger than 1 MiB");
return text;
})()`

// Evaluate opens a page with the stored cookies of its site, runs the script's
// function on it and returns the function's result as JSON. Downloads the page
// starts are refused. A page that is a file gives the browser.not_a_page error
// of ResolvePage, without a browser being started.
func (r *Resolver) Evaluate(ctx context.Context, s domain.PageScript) ([]byte, error) { //nolint:contextcheck // the tab context derives from the browser on purpose
	u, err := url.Parse(s.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, domain.InvalidArgument("browser: %q is not an http(s) URL", s.URL)
	}
	caller := callctx.From(ctx)
	if caller.NoBrowser {
		return nil, domain.InvalidArgumentCode("browser.disabled", nil, "browser: the browser is turned off for this download (browserUsage=never)")
	}
	if caller.Restricted {
		if err := refuseLocal(ctx, u); err != nil {
			return nil, err
		}
	}
	if s.Timeout <= 0 {
		s.Timeout = DefaultEvaluateTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	if err := requirePage(ctx, s.URL); err != nil {
		return nil, err
	}
	group := SiteGroup(s.URL)
	unlock := r.lockGroup(group)
	defer unlock()
	sess, err := r.opts.Manager.Acquire(ctx, group)
	if err != nil {
		return nil, err
	}
	defer sess.Close()
	site := SiteOf(s.URL)
	if r.opts.Cookies != nil {
		if _, err := PushCookies(ctx, sess.Ctx, r.opts.Cookies, site); err != nil {
			r.log.Warn("browser: cannot load stored cookies", "site", site, "error", err)
		}
	}
	// The tab lives on the browser's context: end it with the call's.
	run, stop := context.WithCancel(sess.Ctx)
	defer stop()
	defer context.AfterFunc(ctx, stop)()
	// A dialog would block the page until somebody answered it.
	dialogs := chromedp.Events(run, page.JavascriptDialogOpening)                   //nolint:contextcheck // as above
	if _, err := chromedp.Call(run, page.Enable, page.EnableParams{}); err != nil { //nolint:contextcheck // as above
		return nil, evaluateError(ctx, "open the page", err)
	}
	go func() {
		for _, err := range dialogs {
			if err != nil {
				return
			}
			_, _ = chromedp.Call(run, page.HandleJavaScriptDialog, page.HandleJavaScriptDialogParams{Accept: false})
		}
	}()
	if _, err := chromedp.CallBrowser(run, cdpbrowser.SetDownloadBehavior, cdpbrowser.SetDownloadBehaviorParams{ //nolint:contextcheck // as above
		Behavior: cdpbrowser.SetDownloadBehaviorBehaviorDeny,
	}); err != nil {
		return nil, evaluateError(ctx, "open the page", err)
	}

	// A page may keep loading for ever: give the load part of the time and
	// then run the script on what is there.
	navCtx, cancelNav := context.WithTimeout(run, s.Timeout*2/3)
	navErr := chromedp.Do(navCtx, chromedp.Navigate(s.URL)) //nolint:contextcheck // the tab context derives from the browser on purpose
	slow := errors.Is(navCtx.Err(), context.DeadlineExceeded)
	cancelNav()
	if navErr != nil && !slow {
		return nil, evaluateError(ctx, "open the page", navErr)
	}
	final := s.URL
	if loc, err := chromedp.Run(run, chromedp.Location()); err == nil && loc != "" { //nolint:contextcheck // as above
		final = loc
	}
	if caller.Restricted {
		if f, err := url.Parse(final); err != nil || refuseLocal(ctx, f) != nil {
			return nil, refusedLocal()
		}
	}
	jsURL, err1 := json.Marshal(final)
	jsWait, err2 := json.Marshal(s.WaitFor)
	if err := errors.Join(err1, err2); err != nil {
		return nil, fmt.Errorf("browser: encode the script's arguments: %w", err)
	}
	remaining := s.Timeout
	if end, ok := ctx.Deadline(); ok {
		remaining = time.Until(end)
	}
	expr := fmt.Sprintf(evaluateScript, jsURL, jsWait, max(remaining.Milliseconds()-500, 100), s.Function, MaxEvaluateResult)
	text, err := chromedp.Run(run, chromedp.Evaluate[string](expr, chromedp.EvalAwaitPromise)) //nolint:contextcheck // as above
	if err != nil {
		return nil, evaluateError(ctx, "run the script", err)
	}
	if len(text) > MaxEvaluateResult {
		return nil, domain.InvalidArgument("browser: the script's result is larger than 1 MiB")
	}
	if r.opts.Cookies != nil {
		keep := func(d string) bool { return inSite(d, site) }
		if _, err := PullCookies(ctx, sess.Ctx, r.opts.Cookies, keep); err != nil {
			r.log.Warn("browser: cannot store the cookies of the page", "site", site, "error", err)
		}
	}
	return []byte(text), nil
}

// evaluateError words a failure for the user: a timeout as such, and an
// exception by its message without the stack.
func evaluateError(ctx context.Context, what string, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return domain.InvalidArgumentCode("browser.script_timeout", nil, "browser: the time limit passed before the page's script finished")
	}
	var ex *chromedp.ExceptionError
	if errors.As(err, &ex) && ex.Exception != nil {
		msg, _, _ := strings.Cut(ex.Exception.Description, "\n    at ")
		if msg == "" {
			msg = string(ex.Exception.Value)
		}
		return domain.InvalidArgumentCode("browser.script_failed", map[string]string{"reason": msg}, "browser: the script failed: %s", msg)
	}
	return fmt.Errorf("browser: %s: %w", what, err)
}

func refusedLocal() error {
	return domain.InvalidArgumentCode("browser.local_address", nil, "browser: a browser extension may not open pages of the machine of the daemon")
}

// refuseLocal refuses a page on the machine the daemon runs on.
func refuseLocal(ctx context.Context, u *url.URL) error {
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return refusedLocal()
	}
	ips := []net.IP{net.ParseIP(host)}
	if ips[0] == nil {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		found, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil //nolint:nilerr // unresolvable: the browser fails by itself
		}
		ips = ips[:0]
		for _, a := range found {
			ips = append(ips, a.IP)
		}
	}
	for _, ip := range ips {
		if ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
			return refusedLocal()
		}
	}
	return nil
}
