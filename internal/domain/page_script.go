package domain

import "time"

// PageScript is a request to run a function on a web page in the browser.
type PageScript struct {
	// URL is the page to open (http or https).
	URL string
	// Function is JavaScript source of a function; it is called with
	// {url, waitFor(selector, ms), sleep(ms)} and may be async.
	Function string
	// WaitFor, when set, is a CSS selector that must match before the
	// function is called.
	WaitFor string
	// Timeout bounds the whole call, from opening the page to the result.
	Timeout time.Duration
}
