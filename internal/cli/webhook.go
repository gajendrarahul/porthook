package cli

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/gajendrarahul/porthook/internal/buildinfo"
	"github.com/gajendrarahul/porthook/internal/config"
	"github.com/gajendrarahul/porthook/internal/output"
	"github.com/gajendrarahul/porthook/internal/webhook"
	"github.com/gajendrarahul/porthook/internal/webhook/store"
)

// maxShownBody is how much of a body "inspect" prints as text.
const maxShownBody = 64 << 10

var errUnsafeOutput = errors.New("the body contains bytes that could disturb the terminal; send the output to a file or another program")

func (a *app) webhookCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "webhook",
		Short: "Capture webhooks locally and look at them",
		Args:  noArgs,
		RunE:  showHelp,
	}
	cmd.AddCommand(a.listenCommand(), a.webhookListCommand(), a.webhookInspectCommand(), a.webhookDeleteCommand(), a.webhookPurgeCommand())
	return cmd
}

func (a *app) databasePath() (string, error) {
	dir, err := a.env.UserDataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, buildinfo.Name, "webhooks.db"), nil
}

// openStore opens existing captures. It returns store.ErrNoDatabase if there
// are none.
func (a *app) openStore(cmd *cobra.Command) (*store.Store, error) {
	path, err := a.databasePath()
	if err != nil {
		return nil, err
	}
	return store.Open(cmd.Context(), path)
}

type listFlags struct {
	method, path, since, search string
	limit                       int
}

func (a *app) webhookListCommand() *cobra.Command {
	var f listFlags
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List captured requests, newest first",
		Args:  noArgs,
		RunE:  func(cmd *cobra.Command, _ []string) error { return a.runWebhookList(cmd, f) },
	}
	cmd.Flags().StringVar(&f.method, "method", "", "only this HTTP method")
	cmd.Flags().StringVar(&f.path, "path", "", "only paths containing this text")
	cmd.Flags().StringVar(&f.since, "since", "", "only the last part of history, such as 30m, 12h or 7d")
	cmd.Flags().StringVar(&f.search, "search", "", "only requests containing this text in the path, headers or body")
	cmd.Flags().IntVar(&f.limit, "limit", 50, "show at most this many")
	return cmd
}

type webhookListResult struct {
	Requests []summaryJSON `json:"requests"`
	More     bool          `json:"more"`
}

type summaryJSON struct {
	ID          string `json:"id"`
	ReceivedAt  string `json:"received_at"`
	Method      string `json:"method"`
	Host        string `json:"host"`
	Target      string `json:"target"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
}

func toSummaryJSON(s webhook.Summary, target string) summaryJSON {
	return summaryJSON{s.ID, s.ReceivedAt.UTC().Format(time.RFC3339Nano), s.Method, s.Host, target, s.ContentType, s.Size}
}

func (a *app) runWebhookList(cmd *cobra.Command, f listFlags) error {
	if f.limit < 1 {
		return usageError{errors.New("--limit must be at least 1")}
	}
	filter := store.Filter{Method: f.method, Path: f.path, Search: f.search, Limit: f.limit + 1} // one extra shows whether there are more
	if cmd.Flags().Changed("since") {
		age, err := config.ParseAge(f.since)
		if err != nil {
			return usageError{fmt.Errorf("--since: %w", err)}
		}
		filter.Since = time.Now().Add(-age)
	}
	cfg, _, err := a.load(cmd)
	if err != nil {
		return err
	}
	var found []webhook.Summary
	switch s, err := a.openStore(cmd); {
	case errors.Is(err, store.ErrNoDatabase):
	case err != nil:
		return err
	default:
		defer s.Close()
		if found, err = s.List(cmd.Context(), filter); err != nil {
			return err
		}
	}
	more := len(found) > f.limit
	found = found[:min(len(found), f.limit)]
	redact := webhook.NewRedactor(cfg.Webhook.RedactHeaders.Value)

	if a.json {
		res := webhookListResult{Requests: make([]summaryJSON, 0, len(found)), More: more}
		for _, r := range found {
			res.Requests = append(res.Requests, toSummaryJSON(r, redact.Target(r.Target)))
		}
		return output.JSON(a.env.Stdout, "webhook.list", res)
	}
	if len(found) == 0 {
		msg := "No captured requests match."
		if filter == (store.Filter{Limit: filter.Limit}) {
			msg = "No captured requests. Start capturing with: porthook webhook listen"
		}
		_, err := fmt.Fprintln(a.env.Stdout, msg)
		return err
	}
	var b strings.Builder
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tRECEIVED\tMETHOD\tSIZE\tPATH")
	for _, r := range found {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.ID, r.ReceivedAt.Local().Format("2006-01-02 15:04:05"),
			output.Clean(r.Method), config.FormatSize(r.Size), shorten(output.Clean(redact.Target(r.Target)), 80))
	}
	_ = tw.Flush() // a strings.Builder cannot fail
	if more {
		fmt.Fprintf(&b, "\nShowing the newest %d. Use --limit to see more.\n", f.limit)
	}
	_, err = fmt.Fprint(a.env.Stdout, b.String())
	return err
}

func shorten(s string, limit int) string {
	if r := []rune(s); len(r) > limit {
		return string(r[:limit-3]) + "..."
	}
	return s
}

// oneID checks the argument of commands that take a request ID.
func oneID(_ *cobra.Command, args []string) error {
	if len(args) != 1 {
		return usageError{errors.New("exactly one request ID is needed; see: porthook webhook list")}
	}
	return nil
}

// find opens the store and looks up a request.
func (a *app) find(cmd *cobra.Command, id string) (webhook.Request, error) {
	s, err := a.openStore(cmd)
	if errors.Is(err, store.ErrNoDatabase) {
		return webhook.Request{}, fmt.Errorf("%w has the ID %q", webhook.ErrNotFound, id)
	}
	if err != nil {
		return webhook.Request{}, err
	}
	defer s.Close()
	return s.Get(cmd.Context(), id)
}

func (a *app) webhookInspectCommand() *cobra.Command {
	var raw, showSecrets bool
	cmd := &cobra.Command{
		Use:   "inspect <id>",
		Short: "Show a captured request",
		Args:  oneID,
		RunE: func(cmd *cobra.Command, args []string) error {
			if raw && a.json {
				return usageError{errors.New("use either --raw or --json, not both")}
			}
			cfg, _, err := a.load(cmd)
			if err != nil {
				return err
			}
			r, err := a.find(cmd, args[0])
			if err != nil {
				return err
			}
			if raw {
				if a.env.StdoutTerminal && output.CleanLines(string(r.Body)) != string(r.Body) {
					return errUnsafeOutput
				}
				_, err := a.env.Stdout.Write(r.Body)
				return err
			}
			if !showSecrets {
				redact := webhook.NewRedactor(cfg.Webhook.RedactHeaders.Value)
				r.Header, r.Target = redact.Header(r.Header), redact.Target(r.Target)
			}
			if a.json {
				return output.JSON(a.env.Stdout, "webhook.inspect", toRequestJSON(r, !showSecrets))
			}
			_, err = fmt.Fprint(a.env.Stdout, requestText(r))
			return err
		},
	}
	cmd.Flags().BoolVar(&raw, "raw", false, "write only the exact body")
	cmd.Flags().BoolVar(&showSecrets, "show-secrets", false, "show credentials and signatures in headers and the query")
	return cmd
}

type requestJSON struct {
	summaryJSON
	Proto          string              `json:"proto"`
	RemoteAddr     string              `json:"remote_addr"`
	Headers        map[string][]string `json:"headers"`
	DroppedHeaders []string            `json:"dropped_headers"`
	Redacted       bool                `json:"redacted"`
	Body           bodyJSON            `json:"body"`
}

type bodyJSON struct {
	Encoding string `json:"encoding"`
	Data     string `json:"data"`
}

func toRequestJSON(r webhook.Request, redacted bool) requestJSON {
	dropped := r.DroppedHeaders
	if dropped == nil {
		dropped = []string{}
	}
	return requestJSON{
		summaryJSON: toSummaryJSON(r.Summary, r.Target), Proto: r.Proto, RemoteAddr: r.RemoteAddr, Headers: r.Header,
		DroppedHeaders: dropped, Redacted: redacted, Body: bodyJSON{"base64", base64.StdEncoding.EncodeToString(r.Body)},
	}
}

func requestText(r webhook.Request) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s\n\n", output.Clean(r.Method), output.Clean(r.Target))
	line := func(label, value string) { fmt.Fprintf(&b, "  %-10s%s\n", label, output.Clean(value)) }
	line("ID", r.ID)
	line("Received", r.ReceivedAt.Local().Format("2006-01-02 15:04:05.000 MST"))
	line("From", r.RemoteAddr)
	line("Host", r.Host)

	b.WriteString("\nHeaders\n")
	for _, name := range slices.Sorted(maps.Keys(r.Header)) {
		for _, v := range r.Header[name] {
			fmt.Fprintf(&b, "  %s: %s\n", output.Clean(name), output.Clean(v))
		}
	}
	for _, name := range r.DroppedHeaders {
		fmt.Fprintf(&b, "  %s: (not stored)\n", output.Clean(name))
	}
	fmt.Fprintf(&b, "\nBody (%s)\n%s\n", config.FormatSize(r.Size), bodyText(r.Body))
	return b.String()
}

func bodyText(body []byte) string {
	if len(body) == 0 {
		return "  (empty)"
	}
	if !utf8.Valid(body) || bytes.IndexByte(body, 0) >= 0 {
		return "  (binary or compressed; use --raw and send the output to a file)"
	}
	var pretty bytes.Buffer
	if json.Indent(&pretty, body, "", "  ") == nil {
		body = pretty.Bytes()
	}
	if len(body) > maxShownBody {
		return output.CleanLines(strings.ToValidUTF8(string(body[:maxShownBody]), "")) + "\n(cut here; use --raw for the whole body)"
	}
	return output.CleanLines(strings.TrimSuffix(string(body), "\n"))
}

func (a *app) webhookDeleteCommand() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "delete <id>...",
		Short: "Delete captured requests",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) == 0 {
				return usageError{errors.New("at least one request ID is needed; see: porthook webhook list")}
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, _, err := a.load(cmd); err != nil {
				return err
			}
			s, err := a.openStore(cmd)
			if errors.Is(err, store.ErrNoDatabase) {
				return fmt.Errorf("%w has the ID %q", webhook.ErrNotFound, args[0])
			}
			if err != nil {
				return err
			}
			defer s.Close()
			var ids []string
			for _, arg := range args { // find them all before deleting any
				id, err := s.Resolve(cmd.Context(), arg)
				if err != nil {
					return err
				}
				ids = append(ids, id)
			}
			slices.Sort(ids)
			ids = slices.Compact(ids)
			if err := a.confirmDelete(cmd, yes, fmt.Sprintf("Delete %s (%s)?", requests(int64(len(ids))), strings.Join(ids, ", "))); err != nil {
				return err
			}
			n, err := s.Delete(cmd.Context(), ids)
			return a.reportDeleted("webhook.delete", n, err)
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	return cmd
}

func (a *app) webhookPurgeCommand() *cobra.Command {
	var olderThan string
	var all, yes bool
	cmd := &cobra.Command{
		Use:   "purge",
		Short: "Delete old captured requests, or all of them",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			byAge := cmd.Flags().Changed("older-than")
			if byAge == all {
				return usageError{errors.New("use either --older-than or --all")}
			}
			var before time.Time
			if byAge {
				age, err := config.ParseAge(olderThan)
				if err != nil {
					return usageError{fmt.Errorf("--older-than: %w", err)}
				}
				before = time.Now().Add(-age)
			}
			if _, _, err := a.load(cmd); err != nil {
				return err
			}
			s, err := a.openStore(cmd)
			if errors.Is(err, store.ErrNoDatabase) {
				return a.reportDeleted("webhook.purge", 0, nil)
			}
			if err != nil {
				return err
			}
			defer s.Close()
			n, err := s.Count(cmd.Context(), before)
			if err != nil {
				return err
			}
			if n > 0 {
				if err := a.confirmDelete(cmd, yes, fmt.Sprintf("Delete %s?", requests(n))); err != nil {
					return err
				}
				n, err = s.Purge(cmd.Context(), before)
			}
			return a.reportDeleted("webhook.purge", n, err)
		},
	}
	cmd.Flags().StringVar(&olderThan, "older-than", "", "delete requests older than this, such as 12h or 7d")
	cmd.Flags().BoolVar(&all, "all", false, "delete every request")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	return cmd
}

func (a *app) confirmDelete(cmd *cobra.Command, yes bool, question string) error {
	switch {
	case yes:
		return nil
	case a.json || !a.env.Interactive:
		return errNeedsConfirmation
	}
	return a.confirm(cmd.Context(), question+" This cannot be undone. [y/N] ")
}

type deletedResult struct {
	Deleted int64 `json:"deleted"`
}

func (a *app) reportDeleted(kind string, n int64, err error) error {
	if err != nil {
		return err
	}
	if a.json {
		return output.JSON(a.env.Stdout, kind, deletedResult{n})
	}
	_, err = fmt.Fprintf(a.env.Stdout, "Deleted %s.\n", requests(n))
	return err
}

func requests(n int64) string {
	if n == 1 {
		return "1 request"
	}
	return fmt.Sprintf("%d requests", n)
}
