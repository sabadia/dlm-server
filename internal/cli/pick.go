package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/sabadia/dlm-server/internal/cli/output"
	"github.com/sabadia/dlm-server/internal/client"
)

// codeMultipleLinks is the problem code of a page with several files.
const codeMultipleLinks = "plugin.multiple_links"

// parsePick reads a choice such as "1,3-5" or "all" among n files and returns
// their indexes, in order and without repeats.
func parsePick(s string, n int) ([]int, error) {
	chosen := make([]bool, n)
	for _, part := range strings.Split(strings.ReplaceAll(s, " ", ""), ",") {
		if strings.EqualFold(part, "all") {
			for i := range chosen {
				chosen[i] = true
			}
			continue
		}
		from, to, ranged := strings.Cut(part, "-")
		if !ranged {
			to = from
		}
		a, errA := strconv.Atoi(from)
		b, errB := strconv.Atoi(to)
		if errA != nil || errB != nil || a < 1 || b < a || b > n {
			return nil, fmt.Errorf("%q is not a choice among 1-%d (for example 1,3-5 or all)", part, n)
		}
		for i := a; i <= b; i++ {
			chosen[i-1] = true
		}
	}
	var out []int
	for i, ok := range chosen {
		if ok {
			out = append(out, i)
		}
	}
	return out, nil
}

// printable drops the control characters of a text a web page chose, so that
// it cannot drive the terminal.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsGraphic(r) {
			return r
		}
		return -1
	}, s)
}

func printLinks(w io.Writer, links []client.PluginLink) error {
	t := output.Table{Columns: []string{"#", "name", "size", "url"}}
	for i, l := range links {
		size := int64(-1)
		if l.Size > 0 {
			size = l.Size
		}
		t.Rows = append(t.Rows, []string{strconv.Itoa(i + 1), printable(l.Name), formatSize(size), printable(l.Source.CurrentURL)})
	}
	format, err := output.ParseFormat("table")
	if err != nil {
		return fmt.Errorf("cli: %w", err)
	}
	return output.New(w, format).Print(links, func() output.Table { return t }) //nolint:wrapcheck // already says what failed
}

// chooseLinks picks files by the --pick value, or by asking on the terminal.
// Without either it prints the list and fails.
func chooseLinks(cmd *cobra.Command, links []client.PluginLink, pick string) ([]client.PluginLink, error) {
	if pick == "" {
		errw := cmd.ErrOrStderr()
		if err := printLinks(errw, links); err != nil {
			return nil, err
		}
		in, ok := cmd.InOrStdin().(*os.File)
		if !ok || !term.IsTerminal(int(in.Fd())) { //nolint:gosec // a file descriptor fits in an int
			return nil, &usageError{err: fmt.Errorf("the page has %d files: choose with --pick (for example --pick 1,3-5 or --pick all)", len(links))}
		}
		_, _ = fmt.Fprint(errw, "Files to download (for example 1,3-5 or all; Enter cancels): ") //nolint:errcheck // a prompt
		line, err := bufio.NewReader(in).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("cli: read the choice: %w", err)
		}
		if pick = strings.TrimSpace(line); pick == "" {
			return nil, errors.New("nothing chosen")
		}
	}
	indexes, err := parsePick(pick, len(links))
	if err != nil {
		return nil, &usageError{err: err}
	}
	out := make([]client.PluginLink, len(indexes))
	for i, n := range indexes {
		out[i] = links[n]
	}
	return out, nil
}

// addPicked looks up a page with several files, lets the user choose and adds
// one task per chosen file, with the settings of the original request.
func (a *app) addPicked(ctx context.Context, cmd *cobra.Command, c *client.Client, req client.CreateTaskRequest, settings json.RawMessage, pick string) error {
	found, err := c.ResolveTask(ctx, client.ResolveRequest{URL: req.URL, Source: req.Source, QueueID: req.QueueID, Settings: settings})
	if err != nil {
		return err //nolint:wrapcheck // client errors are already user-facing
	}
	if len(found.Links) == 0 {
		return errors.New("the page's files changed while it was looked up: try again")
	}
	// The rule may want every file; --pick still wins.
	if pick == "" && found.AddAll {
		pick = "all"
	}
	links, err := chooseLinks(cmd, found.Links, pick)
	if err != nil {
		return err
	}
	reqs := make([]client.CreateTaskRequest, len(links))
	for i := range links {
		reqs[i] = req
		reqs[i].URL, reqs[i].Source, reqs[i].Name = "", &links[i].Source, links[i].Name
	}
	items, err := c.CreateTasks(ctx, reqs)
	if err != nil {
		return err //nolint:wrapcheck // client errors are already user-facing
	}
	return a.printBatch(cmd, items)
}
