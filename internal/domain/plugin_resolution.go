package domain

// PluginLink is one of several files a plugin found on a page. Source is ready
// to create a task from: the plugin is not asked about it again.
type PluginLink struct {
	Name string `json:"name,omitempty" doc:"Suggested file name."`
	// Size is what the plugin says, not a probe's result.
	Size   int64      `json:"size,omitempty" doc:"Size in bytes when the plugin knows it."`
	Source LinkSource `json:"source" doc:"Pass it to create-task or in a batch to download this file."`
}

// LinkSource is a Source as create-task accepts it: without what only the
// daemon writes (the fingerprint and the redirect target).
type LinkSource struct {
	CurrentURL    string            `json:"currentUrl"`
	OriginalURL   string            `json:"originalUrl,omitempty"`
	PageURL       string            `json:"pageUrl,omitempty"`
	Referrer      string            `json:"referrer,omitempty"`
	Method        string            `json:"method,omitempty"`
	Body          []byte            `json:"body,omitempty"`
	Headers       map[string]string `json:"headers,omitempty"`
	UserAgent     string            `json:"userAgent,omitempty"`
	CookieDomains []string          `json:"cookieDomains,omitempty"`
	MediaHint     string            `json:"mediaHint,omitempty"`
	Mirrors       []string          `json:"mirrors,omitempty"`
	StreamKind    string            `json:"streamKind,omitempty"`
	ResolverKind  ResolverKind      `json:"resolverKind,omitempty"`
}

// Link drops what a request may not set.
func (s Source) Link() LinkSource {
	return LinkSource{
		CurrentURL: s.CurrentURL, OriginalURL: s.OriginalURL, PageURL: s.PageURL, Referrer: s.Referrer,
		Method: s.Method, Body: s.Body, Headers: s.Headers, UserAgent: s.UserAgent, CookieDomains: s.CookieDomains,
		MediaHint: s.MediaHint, Mirrors: s.Mirrors, StreamKind: s.StreamKind, ResolverKind: s.ResolverKind,
	}
}

// Source is the reverse of Source.Link.
func (l LinkSource) Source() Source {
	return Source{
		CurrentURL: l.CurrentURL, OriginalURL: l.OriginalURL, PageURL: l.PageURL, Referrer: l.Referrer,
		Method: l.Method, Body: l.Body, Headers: l.Headers, UserAgent: l.UserAgent, CookieDomains: l.CookieDomains,
		MediaHint: l.MediaHint, Mirrors: l.Mirrors, StreamKind: l.StreamKind, ResolverKind: l.ResolverKind,
	}
}

// PluginResolution is a plugin's answer for a link: one file (Source and
// Name), several (Links), or a reason why there is none (Failure).
type PluginResolution struct {
	Plugin string
	Source Source
	Name   string
	Title  string
	Links  []PluginLink
	// AddAll says that every link is wanted: do not ask which.
	AddAll  bool
	Failure string
}
