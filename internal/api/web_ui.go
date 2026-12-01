package api

import (
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/sabadia/dlm-server/internal/config"
	"github.com/sabadia/dlm-server/internal/webui"
)

// newWebUI builds the handler of the web UI, or returns nil when it is off.
// The UI comes from root when given (tests), else from server.web_dir, else
// from the copy built into the binary.
func newWebUI(cfg *config.Config, root fs.FS, log *slog.Logger) (http.Handler, error) {
	if !cfg.Server.WebUI {
		return nil, nil //nolint:nilnil // no handler is the way to say the UI is off
	}
	opts := webui.Options{Logger: log}
	switch {
	case root != nil:
	case cfg.Server.WebDir != "":
		info, err := os.Stat(cfg.Server.WebDir)
		if err != nil || !info.IsDir() {
			return nil, fmt.Errorf("api: server.web_dir %q is not a directory", cfg.Server.WebDir)
		}
		root, opts.NoCache = os.DirFS(cfg.Server.WebDir), true
	default:
		var err error
		if root, err = webui.Bundled(); err != nil {
			return nil, fmt.Errorf("api: %w", err)
		}
	}
	return webui.New(root, opts), nil
}

// isAPIPath reports whether a path belongs to the API (operations, the MCP
// endpoint, the OpenAPI document and its docs page) and not to the web UI.
func isAPIPath(p string) bool {
	return p == "/v1" || strings.HasPrefix(p, PathPrefix) ||
		p == MCPPath || strings.HasPrefix(p, MCPPath+"/") ||
		strings.HasPrefix(p, "/openapi") || strings.HasPrefix(p, "/docs") || strings.HasPrefix(p, "/schemas")
}

// routeUI sends everything that is not the API to the web UI. It sits inside
// the authentication middleware, so the TrulyLocal answer is known; the UI is
// static code with no data in it, but until a web password is set it is shown
// only to this machine.
func (s *Server) routeUI(api http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case isAPIPath(r.URL.Path):
			api.ServeHTTP(w, r)
		case s.webCreds.Load() == nil && !TrulyLocal(r.Context()):
			webui.Disabled(w, r)
		default:
			s.ui.ServeHTTP(w, r)
		}
	})
}
