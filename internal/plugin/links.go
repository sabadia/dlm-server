package plugin

import (
	"errors"
	"fmt"
	"strings"

	"github.com/sabadia/dlm-server/internal/domain"
)

// Limits of a resolve result.
const (
	maxLinks       = 1000
	maxFailureText = 500
)

// answer is what a resolve hook may return besides the single {url}: a list of
// links, or why there is none.
type answer struct {
	resolution
	Title string        `json:"title"`
	Error string        `json:"error"`
	Links *[]linkResult `json:"links"`
	// AddAll asks clients to add every link without showing the list.
	AddAll bool `json:"addAll"`
}

type linkResult struct {
	resolution
	Size int64 `json:"size"`
}

// parseAnswer reads a resolve hook's result for the link src. handled is false
// when the plugin declined.
func parseAnswer(v any, src domain.Source) (out domain.PluginResolution, handled bool, err error) {
	if v == nil {
		return out, false, nil
	}
	var a answer
	if err := decode(v, &a); err != nil {
		return out, false, err
	}
	if msg := strings.TrimSpace(a.Error); msg != "" {
		if r := []rune(msg); len(r) > maxFailureText {
			msg = string(r[:maxFailureText])
		}
		return domain.PluginResolution{Source: src, Failure: msg}, true, nil
	}
	if a.Links == nil {
		if strings.TrimSpace(a.URL) == "" {
			return out, false, errors.New("the result has no url")
		}
		return domain.PluginResolution{Source: a.apply(src), Name: a.Name}, true, nil
	}
	out = domain.PluginResolution{Source: src, Title: strings.TrimSpace(a.Title)}
	links := *a.Links
	switch {
	case len(links) == 0:
		out.Failure = "no files were found"
		return out, true, nil
	case len(links) > maxLinks:
		out.Failure = fmt.Sprintf("more than %d files were found", maxLinks)
		return out, true, nil
	}
	page := src.PageURL
	if page == "" {
		page = src.CurrentURL
	}
	seen := make(map[string]bool, len(links))
	for i, l := range links {
		if strings.TrimSpace(l.URL) == "" {
			return out, false, fmt.Errorf("link %d has no url", i+1)
		}
		next := l.apply(src)
		if next.Referrer == "" {
			next.Referrer = page
		}
		if err := next.Validate(); err != nil {
			return out, false, fmt.Errorf("link %d: %w", i+1, err)
		}
		if seen[next.CurrentURL] {
			continue
		}
		seen[next.CurrentURL] = true
		out.Links = append(out.Links, domain.PluginLink{Name: strings.TrimSpace(l.Name), Size: max(l.Size, 0), Source: next.Link()})
	}
	if len(out.Links) == 1 {
		// One file is the ordinary case: the task keeps the page as its first
		// link, like a single {url}.
		out.Source, out.Name, out.Links = out.Links[0].Source.Source(), out.Links[0].Name, nil
		out.Source.OriginalURL = src.OriginalURL
		if out.Source.OriginalURL == "" {
			out.Source.OriginalURL = src.CurrentURL
		}
		return out, true, nil
	}
	out.AddAll = a.AddAll
	// The duplicate check compares first links too: each file needs its own.
	for i := range out.Links {
		out.Links[i].Source.OriginalURL = out.Links[i].Source.CurrentURL
	}
	return out, true, nil
}
