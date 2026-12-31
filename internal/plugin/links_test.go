package plugin

import (
	"strings"
	"testing"

	"github.com/sabadia/dlm-server/internal/domain"
)

func TestParseAnswer(t *testing.T) {
	page := domain.Source{CurrentURL: "https://site.test/p"}
	link := func(u string) map[string]any { return map[string]any{"url": u} }
	parse := func(v any) (domain.PluginResolution, bool, error) { return parseAnswer(v, page) }

	got, ok, err := parse(map[string]any{"title": " T ", "links": []any{
		map[string]any{"url": "https://cdn.test/a", "name": "a.mp4", "size": 5, "streamKind": "hls"},
		link("https://cdn.test/b"), link("https://cdn.test/a"),
	}})
	if err != nil || !ok || got.Title != "T" || len(got.Links) != 2 {
		t.Fatalf("two links = %+v %v %v", got, ok, err)
	}
	a := got.Links[0]
	if a.Name != "a.mp4" || a.Size != 5 || a.Source.StreamKind != "hls" || a.Source.ResolverKind != domain.ResolverPlugin ||
		a.Source.OriginalURL != a.Source.CurrentURL || a.Source.PageURL != page.CurrentURL || a.Source.Referrer != page.CurrentURL {
		t.Errorf("first = %+v", a)
	}

	got, _, err = parse(map[string]any{"addAll": true, "links": []any{link("https://cdn.test/a"), link("https://cdn.test/b")}})
	if err != nil || !got.AddAll {
		t.Errorf("addAll = %+v %v", got, err)
	}

	got, _, err = parse(map[string]any{"links": []any{map[string]any{"url": "https://cdn.test/a", "name": "n"}}})
	if err != nil || got.Links != nil || got.Name != "n" || got.Source.CurrentURL != "https://cdn.test/a" || got.Source.OriginalURL != page.CurrentURL {
		t.Errorf("one link = %+v %v", got, err)
	}

	for name, v := range map[string]map[string]any{
		"none":     {"links": []any{}},
		"error":    {"error": strings.Repeat("x", 900)},
		"too many": {"links": make([]any, maxLinks+1)},
	} {
		got, ok, err := parse(v)
		if err != nil || !ok || got.Failure == "" || len(got.Failure) > maxFailureText {
			t.Errorf("%s = %.60q %v %v", name, got.Failure, ok, err)
		}
	}
	for name, v := range map[string]any{
		"relative": map[string]any{"links": []any{link("/a"), link("https://cdn.test/b")}},
		"no url":   map[string]any{"links": []any{map[string]any{"name": "a"}}},
		"not list": map[string]any{"links": "https://cdn.test/a"},
		"empty":    map[string]any{},
		"a string": "https://cdn.test/a",
	} {
		if _, _, err := parse(v); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, ok, err := parse(nil); ok || err != nil {
		t.Errorf("null = %v %v", ok, err)
	}
}
