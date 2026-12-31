package plugin

import (
	"strings"

	"github.com/sabadia/dlm-server/internal/domain"
)

// userPattern is one URL pattern from a plugin's settings. Unlike a manifest
// pattern it is matched part by part, so that a * in the host can never take
// in a path: https://*.example.com/* does not match
// https://evil.test/x.example.com/.
type userPattern struct {
	scheme, host, path string // scheme "" means http or https
}

// splitURL cuts a link into scheme, host and the rest, dropping user
// information, default ports and the fragment. A backslash ends the host, as
// it does in a browser.
func splitURL(raw string) (scheme, host, path string, ok bool) {
	raw = strings.ToLower(strings.TrimSpace(raw))
	scheme, rest, ok := strings.Cut(raw, "://")
	if !ok {
		return "", "", "", false
	}
	rest, _, _ = strings.Cut(rest, "#")
	if i := strings.IndexAny(rest, `/?\`); i >= 0 {
		host, path = rest[:i], rest[i:]
	} else {
		host = rest
	}
	if i := strings.LastIndex(host, "@"); i >= 0 {
		host = host[i+1:]
	}
	switch scheme {
	case "http":
		host = strings.TrimSuffix(host, ":80")
	case "https":
		host = strings.TrimSuffix(host, ":443")
	}
	if path == "" || path[0] == '?' {
		path = "/" + path
	}
	return scheme, host, path, true
}

func parsePattern(p string) (userPattern, bool) {
	p = strings.ToLower(strings.TrimSpace(p))
	if p == "" {
		return userPattern{}, false
	}
	if p == "*" {
		return userPattern{host: "*", path: "*"}, true
	}
	anyScheme := !strings.Contains(p, "://")
	if anyScheme {
		p = "http://" + p
	}
	scheme, host, path, ok := splitURL(p)
	if !ok || host == "" {
		return userPattern{}, false
	}
	if anyScheme {
		scheme = ""
	}
	return userPattern{scheme: scheme, host: host, path: path}, true
}

func (p userPattern) matches(url string) bool {
	scheme, host, path, ok := splitURL(url)
	if !ok || host == "" {
		return false
	}
	if p.scheme == "" {
		if scheme != "http" && scheme != "https" {
			return false
		}
	} else if !globMatch(p.scheme, scheme) {
		return false
	}
	if !globMatch(p.host, host) {
		return false
	}
	// A trailing slash makes no difference.
	other := path + "/"
	if len(path) > 1 && strings.HasSuffix(path, "/") {
		other = strings.TrimSuffix(path, "/")
	}
	return globMatch(p.path, path) || globMatch(p.path, other)
}

// matchColumn resolves a matchConfig reference: a stringList setting, or
// "list.column" for a stringList column of a list.
func matchColumn(s *domain.ConfigSchema, ref string) (list, key string, ok bool) {
	if s == nil {
		return "", "", false
	}
	list, key, nested := strings.Cut(ref, ".")
	if !nested {
		list, key = "", list
	}
	for _, f := range s.Fields {
		if !nested && f.Key == key {
			return "", key, f.Type == domain.ConfigStringList
		}
		if nested && f.Key == list && f.Type == domain.ConfigList {
			for _, c := range f.Fields {
				if c.Key == key {
					return list, key, c.Type == domain.ConfigStringList
				}
			}
		}
	}
	return "", "", false
}

// configPatterns collects the patterns a reference names from normalized
// settings. A list item whose "enabled" is false contributes none.
func configPatterns(s *domain.ConfigSchema, ref string, values map[string]any) []userPattern {
	list, key, ok := matchColumn(s, ref)
	if !ok {
		return nil
	}
	items := []any{values}
	if list != "" {
		items, _ = values[list].([]any)
	}
	var out []userPattern
	for _, item := range items {
		obj, ok := item.(map[string]any)
		if !ok || obj["enabled"] == false {
			continue
		}
		patterns, _ := obj[key].([]any)
		for _, p := range patterns {
			s, _ := p.(string)
			if up, ok := parsePattern(s); ok {
				out = append(out, up)
			}
		}
	}
	return out
}
