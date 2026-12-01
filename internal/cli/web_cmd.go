package cli

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/sabadia/dlm-server/internal/cli/output"
	"github.com/sabadia/dlm-server/internal/client"
	"github.com/sabadia/dlm-server/internal/webauth"
)

func (a *app) newWebCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "web",
		Short: "The web UI: where it is, and who may sign in",
		Long: "The daemon serves a web UI at its address (http://127.0.0.1:17171/ by default). On this machine it opens without a password. " +
			"Other machines get the UI only once a web username and password are set (`dlm web password set`), and the daemon listens beyond this machine " +
			"(`dlm tls init --apply`, then server.allow_remote and server.address, see `dlm config`). The API itself keeps accepting bearer tokens either way.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(a.newWebStatusCommand(), a.newWebURLCommand(), a.newWebLoginCommand(), a.newWebLogoutCommand(),
		a.newWebPasswordCommand(), a.newWebSessionsCommand())
	return cmd
}

func (a *app) newWebStatusCommand() *cobra.Command {
	return &cobra.Command{
		Use:         "status",
		Short:       "Show how a browser gets into the web UI",
		Args:        cobra.NoArgs,
		Annotations: map[string]string{annotationOperationID: "get-auth-session"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.newClient(cmd, client.DefaultTimeout)
			if err != nil {
				return err
			}
			s, err := c.AuthSession(cmd.Context())
			if err != nil {
				return err //nolint:wrapcheck // client errors are already user-facing
			}
			return a.printer(cmd).Print(s, func() output.Table { //nolint:wrapcheck // stdout write errors need no context
				return output.Table{
					Columns: []string{"password set", "login required", "auto login", "web UI", "local", "tls"},
					Rows: [][]string{{
						fmt.Sprint(s.PasswordSet), fmt.Sprint(s.LoginRequired), fmt.Sprint(s.AutoLogin),
						fmt.Sprint(s.WebEnabled), fmt.Sprint(s.Local), fmt.Sprint(s.TLS),
					}},
				}
			})
		},
	}
}

func (a *app) newWebURLCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "url",
		Short: "Print the address of the web UI",
		Long:  "Print the address the web UI is served at: the running daemon's, or the one the configuration would listen on.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := a.loadConfig(cmd)
			if err != nil {
				return err
			}
			u := a.serverURL
			if u == "" {
				if u = a.runningDaemonURL(cmd, cfg); u == "" {
					if u, err = client.BaseURL(cfg); err != nil {
						return fmt.Errorf("cli: %w", err)
					}
				}
			}
			out := struct {
				URL string `json:"url"`
			}{u + "/"}
			return a.printer(cmd).Print(out, func() output.Table { //nolint:wrapcheck // stdout write errors need no context
				return output.Table{Columns: []string{"url"}, Rows: [][]string{{out.URL}}}
			})
		},
	}
}

func (a *app) newWebLoginCommand() *cobra.Command {
	var user, password string
	var stdin bool
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Check a web username and password",
		Long: "Check the web username and password against the daemon, as the browser's sign-in does. The session it starts lives in a cookie this command " +
			"does not keep, so this only tells you whether the credentials work (and how long a session lasts). With no password set it works only on this machine.",
		Example: "  echo 'my password' | dlm web login --user admin --password-stdin",
		Args:    cobra.NoArgs,
		Annotations: map[string]string{
			annotationOperationID: "web-login",
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			pw, err := readPassword(cmd, password, stdin)
			if err != nil {
				return err
			}
			c, err := a.newClient(cmd, client.DefaultTimeout)
			if err != nil {
				return err
			}
			r, err := c.WebLogin(cmd.Context(), user, pw)
			if err != nil {
				return err //nolint:wrapcheck // client errors are already user-facing
			}
			return a.printer(cmd).Print(r, func() output.Table { //nolint:wrapcheck // stdout write errors need no context
				return output.Table{Columns: []string{"user", "session lasts until idle at"}, Rows: [][]string{{r.User, r.ExpiresAt.Local().Format(time.DateTime)}}}
			})
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&user, "user", "", "the web username")
	fl.StringVar(&password, "password", "", "password (visible in the process list: prefer --password-stdin)")
	fl.BoolVar(&stdin, "password-stdin", false, "read the password from the first line of stdin")
	return cmd
}

func (a *app) newWebLogoutCommand() *cobra.Command {
	return &cobra.Command{
		Use:         "logout",
		Short:       "End the browser session of this request (there is none from the CLI)",
		Long:        "Ends the browser session a request carries and clears its cookie. The CLI has no browser session, so this changes nothing; it exists for scripts that drive the web sign-in. To end sessions use `dlm web sessions revoke`.",
		Args:        cobra.NoArgs,
		Annotations: map[string]string{annotationOperationID: "web-logout"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.newClient(cmd, client.DefaultTimeout)
			if err != nil {
				return err
			}
			return c.WebLogout(cmd.Context()) //nolint:wrapcheck // client errors are already user-facing
		},
	}
}

func (a *app) newWebPasswordCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "password",
		Short: "Set or remove the web username and password",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(a.newWebPasswordSetCommand(), a.newWebPasswordClearCommand())
	return cmd
}

// daemonRunning reports whether the command should talk to a daemon (one is
// running, or --server names one) or work on the config file alone.
func (a *app) daemonRunning(cmd *cobra.Command) (bool, error) {
	if a.serverURL != "" {
		return true, nil
	}
	cfg, err := a.loadConfig(cmd)
	if err != nil {
		return false, err
	}
	return a.runningDaemonURL(cmd, cfg) != "", nil
}

func (a *app) newWebPasswordSetCommand() *cobra.Command {
	var user, password string
	var stdin bool
	cmd := &cobra.Command{
		Use:   "set",
		Short: "Set the web username and password",
		Long: "Set the username and password a browser signs in to the web UI with. They are needed before other machines can use the web UI. " +
			"With the daemon running the change applies at once and ends other browser sessions; with it stopped the config file is written and the daemon reads it when it starts. " +
			"The password is stored as an argon2id hash. Without --password-stdin or --password you are asked for it (hidden).",
		Example: "  dlm web password set --user admin\n  echo 'a long password' | dlm web password set --user admin --password-stdin",
		Args:    cobra.NoArgs,
		Annotations: map[string]string{
			annotationOperationID: "set-web-password",
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if user == "" {
				user = "admin"
			}
			if err := webauth.CheckUsername(user); err != nil {
				return &usageError{err: err}
			}
			pw, err := readNewPassword(cmd, password, stdin)
			if err != nil {
				return err
			}
			if err := webauth.CheckPassword(pw); err != nil {
				return &usageError{err: err}
			}
			running, err := a.daemonRunning(cmd)
			if err != nil {
				return err
			}
			var res client.WebPasswordState
			note := ""
			if running {
				c, err := a.newClient(cmd, client.DefaultTimeout)
				if err != nil {
					return err
				}
				r, err := c.SetWebPassword(cmd.Context(), user, pw, "")
				if err != nil {
					return err //nolint:wrapcheck // client errors are already user-facing
				}
				res = *r
			} else {
				cfg, err := a.loadConfig(cmd)
				if err != nil {
					return err
				}
				hash, err := webauth.Hash(pw)
				if err != nil {
					return fmt.Errorf("cli: %w", err)
				}
				if err := cfg.SetWebAuth(user, hash); err != nil {
					return fmt.Errorf("cli: write the config file: %w", err)
				}
				res = client.WebPasswordState{PasswordSet: true, Username: user}
				note = "the daemon is not running: the password applies when it starts"
			}
			if note != "" && a.format == output.FormatTable {
				writeErr(cmd.ErrOrStderr(), "note: "+note)
			}
			return a.printer(cmd).Print(res, func() output.Table { //nolint:wrapcheck // stdout write errors need no context
				return output.Table{Columns: []string{"user", "password set", "other sessions ended"}, Rows: [][]string{{res.Username, fmt.Sprint(res.PasswordSet), fmt.Sprint(res.SessionsRevoked)}}}
			})
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&user, "user", "", "the web username (default admin)")
	fl.StringVar(&password, "password", "", "password (visible in the process list: prefer --password-stdin)")
	fl.BoolVar(&stdin, "password-stdin", false, "read the password from the first line of stdin")
	return cmd
}

func (a *app) newWebPasswordClearCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "clear",
		Short: "Remove the web username and password",
		Long: "Remove the web username and password. Bearer tokens keep working. Afterwards only this machine can use the web UI, without a password. " +
			"With the daemon running it also ends every browser session.",
		Args:        cobra.NoArgs,
		Annotations: map[string]string{annotationOperationID: "clear-web-password"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			running, err := a.daemonRunning(cmd)
			if err != nil {
				return err
			}
			var res client.WebPasswordState
			if running {
				c, err := a.newClient(cmd, client.DefaultTimeout)
				if err != nil {
					return err
				}
				r, err := c.ClearWebPassword(cmd.Context())
				if err != nil {
					return err //nolint:wrapcheck // client errors are already user-facing
				}
				res = *r
			} else {
				cfg, err := a.loadConfig(cmd)
				if err != nil {
					return err
				}
				if err := cfg.ClearWebAuth(); err != nil {
					return fmt.Errorf("cli: write the config file: %w", err)
				}
				if a.format == output.FormatTable {
					writeErr(cmd.ErrOrStderr(), "note: the daemon is not running: the change applies when it starts")
				}
			}
			return a.printer(cmd).Print(res, func() output.Table { //nolint:wrapcheck // stdout write errors need no context
				return output.Table{Columns: []string{"password set", "sessions ended"}, Rows: [][]string{{fmt.Sprint(res.PasswordSet), fmt.Sprint(res.SessionsRevoked)}}}
			})
		},
	}
}

func (a *app) newWebSessionsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "sessions",
		Short: "The browsers signed in to the web UI",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(
		&cobra.Command{
			Use:         "list",
			Short:       "List the signed-in browser sessions",
			Args:        cobra.NoArgs,
			Annotations: map[string]string{annotationOperationID: "list-web-sessions"},
			RunE: func(cmd *cobra.Command, _ []string) error {
				c, err := a.newClient(cmd, client.DefaultTimeout)
				if err != nil {
					return err
				}
				list, err := c.ListWebSessions(cmd.Context())
				if err != nil {
					return err //nolint:wrapcheck // client errors are already user-facing
				}
				if list == nil {
					list = []client.WebSession{}
				}
				return a.printer(cmd).Print(list, func() output.Table { //nolint:wrapcheck // stdout write errors need no context
					t := output.Table{Columns: []string{"id", "user", "from", "browser", "signed in", "last seen"}}
					for _, s := range list {
						t.Rows = append(t.Rows, []string{
							s.ID, s.Username, s.RemoteAddr, s.UserAgent,
							s.CreatedAt.Local().Format(time.DateTime), s.LastSeenAt.Local().Format(time.DateTime),
						})
					}
					return t
				})
			},
		},
		&cobra.Command{
			Use:         "revoke ID",
			Aliases:     []string{"rm"},
			Short:       "Sign a browser session out",
			Args:        cobra.ExactArgs(1),
			Annotations: map[string]string{annotationOperationID: "delete-web-session"},
			RunE: func(cmd *cobra.Command, args []string) error {
				c, err := a.newClient(cmd, client.DefaultTimeout)
				if err != nil {
					return err
				}
				return c.DeleteWebSession(cmd.Context(), args[0]) //nolint:wrapcheck // client errors are already user-facing
			},
		},
	)
	return cmd
}

// readNewPassword is readPassword for a password being chosen: without a flag
// it asks twice on the terminal, hidden.
func readNewPassword(cmd *cobra.Command, flagValue string, fromStdin bool) (string, error) {
	if fromStdin || flagValue != "" {
		pw, err := readPassword(cmd, flagValue, fromStdin)
		if err != nil {
			return "", err
		}
		if pw == "" {
			return "", &usageError{err: errors.New("the password is empty")}
		}
		return pw, nil
	}
	f, ok := cmd.InOrStdin().(*os.File)
	if !ok || !term.IsTerminal(int(f.Fd())) { //nolint:gosec // a file descriptor fits in an int
		return "", &usageError{err: errors.New("give --password-stdin (there is no terminal to ask on)")}
	}
	errw := cmd.ErrOrStderr()
	first, err := promptSecret(f, errw, "New password: ")
	if err != nil {
		return "", err
	}
	again, err := promptSecret(f, errw, "Repeat it: ")
	if err != nil {
		return "", err
	}
	if first != again {
		return "", &usageError{err: errors.New("the two passwords differ")}
	}
	return first, nil
}

func promptSecret(in *os.File, out interface{ Write([]byte) (int, error) }, prompt string) (string, error) {
	_, _ = fmt.Fprint(out, prompt)            //nolint:errcheck // a prompt that cannot be written shows up as a failed read next
	b, err := term.ReadPassword(int(in.Fd())) //nolint:gosec // a file descriptor fits in an int
	_, _ = fmt.Fprintln(out)                  //nolint:errcheck // only moves the cursor to the next line
	if err != nil {
		return "", fmt.Errorf("cli: read the password: %w", err)
	}
	return string(b), nil
}
