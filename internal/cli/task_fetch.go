package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sabadia/dlm-server/internal/cli/output"
	"github.com/sabadia/dlm-server/internal/client"
)

func (a *app) newTaskFetchCommand() *cobra.Command {
	var (
		file  int
		to    string
		force bool
	)
	cmd := &cobra.Command{
		Use:   "fetch ID",
		Short: "Copy a finished file from the daemon to this machine",
		Long: "Download a file of a completed task over the API, for a daemon on another machine whose download directory you cannot reach. " +
			"A task that is a folder of files (a torrent) needs --file with the index shown by `dlm task files`. " +
			"The file is saved under the name the daemon gives it, in the current directory unless --to names a file or an existing directory; " +
			"--to - writes it to stdout. An existing file is not replaced without --force. " +
			"The file is written to NAME.part first and renamed when complete, so an interrupted fetch leaves no half-file under its real name.",
		Example:     "  dlm task fetch 01HZX…\n  dlm task fetch 01HZX… --file 3 --to ~/Downloads\n  dlm task fetch 01HZX… --to - | tar -x",
		Args:        cobra.ExactArgs(1),
		Annotations: map[string]string{annotationOperationID: "download-task-file"},
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.newClient(cmd, client.DefaultTimeout)
			if err != nil {
				return err
			}
			if to == "-" {
				_, _, err := c.DownloadTaskFile(cmd.Context(), args[0], file, cmd.OutOrStdout())
				return err //nolint:wrapcheck // client errors are already user-facing
			}
			dest, n, err := fetchToFile(cmd, c, args[0], file, to, force)
			if err != nil {
				return err
			}
			res := struct {
				Path  string `json:"path"`
				Bytes int64  `json:"bytes"`
			}{dest, n}
			return a.printer(cmd).Print(res, func() output.Table { //nolint:wrapcheck // stdout write errors need no context
				return output.Table{Columns: []string{"saved to", "bytes"}, Rows: [][]string{{dest, fmt.Sprint(n)}}}
			})
		},
	}
	fl := cmd.Flags()
	fl.IntVar(&file, "file", -1, "index of the file, for a task that is a folder of files")
	fl.StringVar(&to, "to", "", "a file name, a directory to save into, or - for stdout (default: the current directory)")
	fl.BoolVar(&force, "force", false, "replace an existing file")
	return cmd
}

// fetchToFile downloads into a file next to its final place and renames it
// when complete.
func fetchToFile(cmd *cobra.Command, c *client.Client, id string, file int, to string, force bool) (string, int64, error) {
	// The name is only known from the answer, so the first bytes go to a
	// temporary file in the destination directory and are renamed after.
	dir, wantName := ".", ""
	if to != "" {
		if info, err := os.Stat(to); err == nil && info.IsDir() {
			dir = to
		} else {
			dir, wantName = filepath.Dir(to), filepath.Base(to)
		}
	}
	tmp, err := os.CreateTemp(dir, ".dlm-fetch-*.part")
	if err != nil {
		return "", 0, fmt.Errorf("cli: %w", err)
	}
	tmpName := tmp.Name()
	done := false
	defer func() {
		_ = tmp.Close() //nolint:errcheck // already closed on the success path
		if !done {
			_ = os.Remove(tmpName) //nolint:errcheck // best effort: a leftover .part is harmless
		}
	}()

	name, n, err := c.DownloadTaskFile(cmd.Context(), id, file, tmp)
	if err != nil {
		return "", 0, err //nolint:wrapcheck // client errors are already user-facing
	}
	if err := tmp.Close(); err != nil {
		return "", 0, fmt.Errorf("cli: write %s: %w", tmpName, err)
	}
	if wantName == "" {
		if wantName = safeBaseName(name); wantName == "" {
			wantName = "download-" + id
		}
	}
	dest := filepath.Join(dir, wantName)
	if !force {
		if _, err := os.Lstat(dest); err == nil {
			return "", 0, &usageError{err: fmt.Errorf("%s exists: use --force to replace it, or --to for another name", dest)}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", 0, fmt.Errorf("cli: %w", err)
		}
	}
	if err := os.Rename(tmpName, dest); err != nil {
		return "", 0, fmt.Errorf("cli: save %s: %w", dest, err)
	}
	done = true
	if err := os.Chmod(dest, 0o644); err != nil { //nolint:gosec // a downloaded file is meant to be read; the temp file was created 0600
		return dest, n, fmt.Errorf("cli: %w", err)
	}
	return dest, n, nil
}

// safeBaseName reduces a name the daemon sent to a plain file name: it is
// never trusted to hold a directory.
func safeBaseName(name string) string {
	name = strings.TrimSpace(filepath.Base(filepath.FromSlash(strings.ReplaceAll(name, `\`, "/"))))
	if name == "." || name == ".." || name == string(filepath.Separator) {
		return ""
	}
	return name
}
