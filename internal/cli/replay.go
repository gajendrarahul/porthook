package cli

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/gajendrarahul/porthook/internal/config"
	"github.com/gajendrarahul/porthook/internal/output"
	"github.com/gajendrarahul/porthook/internal/view"
	"github.com/gajendrarahul/porthook/internal/webhook"
	"github.com/gajendrarahul/porthook/internal/webhook/export"
	"github.com/gajendrarahul/porthook/internal/webhook/replay"
	"github.com/gajendrarahul/porthook/internal/webhook/signature"
	"github.com/gajendrarahul/porthook/internal/webhook/store"
)

// errNotAccepted means that a replay was answered, but not with success.
var errNotAccepted = errors.New("the destination did not accept the request")

// notApprovedError tells how to approve a destination.
type notApprovedError struct{ host string }

func (e notApprovedError) Error() string {
	return fmt.Sprintf("%v; if you trust it, add --allow-host %s", replay.ErrNotApproved, e.host)
}
func (e notApprovedError) Unwrap() error { return replay.ErrNotApproved }

type replayFlags struct {
	to              string
	headers, remove []string
	resign          string
	allowHosts      []string
	sendCredentials bool
	timeout         time.Duration
}

func (a *app) webhookReplayCommand() *cobra.Command {
	var f replayFlags
	cmd := &cobra.Command{
		Use:   "replay <id>",
		Short: "Send a captured request again",
		Long: "Send a captured request to a URL and show the response.\n\n" +
			"If the URL has no path, the captured path and query are used. Destinations on other machines\n" +
			"need your approval, and redirects are never followed.",
		Args: oneID,
		RunE: func(cmd *cobra.Command, args []string) error { return a.runReplay(cmd, args[0], f) },
	}
	cmd.Flags().StringVar(&f.to, "to", "", "destination URL (default: replay.default_destination setting)")
	cmd.Flags().StringArrayVar(&f.headers, "header", nil, "set a header, as 'Name: value' (repeatable)")
	cmd.Flags().StringArrayVar(&f.remove, "remove-header", nil, "leave out a header (repeatable)")
	cmd.Flags().StringVar(&f.resign, "resign", "", "sign again with this profile from the signatures setting")
	cmd.Flags().StringArrayVar(&f.allowHosts, "allow-host", nil, "approve this host as a destination (repeatable)")
	cmd.Flags().BoolVar(&f.sendCredentials, "send-credentials", false, "send credential headers to other machines too")
	cmd.Flags().DurationVar(&f.timeout, "timeout", 0, "how long to wait for a response (default: replay.timeout setting)")
	return cmd
}

func (a *app) runReplay(cmd *cobra.Command, id string, f replayFlags) error {
	set, err := parseHeaders(f.headers)
	if err != nil {
		return usageError{err}
	}
	for _, name := range f.remove {
		if err := checkOverride(name); err != nil {
			return usageError{fmt.Errorf("--remove-header: %w", err)}
		}
	}
	for _, h := range f.allowHosts {
		if err := config.CheckHost(h); err != nil {
			return usageError{fmt.Errorf("--allow-host: %w", err)}
		}
	}
	cfg, _, err := a.load(cmd)
	if err != nil {
		return err
	}
	service := a.replayService(cfg)
	service.AllowedHosts = slices.Concat(service.AllowedHosts, f.allowHosts)
	if cmd.Flags().Changed("timeout") {
		if service.Timeout = f.timeout; f.timeout <= 0 {
			return usageError{errors.New("--timeout must be positive")}
		}
	}
	o := replay.Options{To: f.to, Set: set, Remove: f.remove, SendCredentials: f.sendCredentials}
	if o.To == "" {
		if o.To = cfg.Replay.DefaultDestination.Value; o.To == "" {
			return usageError{errors.New("--to is needed because replay.default_destination is not set")}
		}
	}
	if cmd.Flags().Changed("resign") {
		if o.Resign, err = a.profile(cfg, f.resign); err != nil {
			return usageError{err}
		}
	}

	r, err := a.find(cmd, id)
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	plan, err := service.Prepare(ctx, r, o)
	if err != nil {
		return err
	}
	warnings := view.PlanWarnings(plan)
	if plan.NeedsApproval {
		if a.json || !a.env.Interactive {
			return notApprovedError{plan.Hostname()}
		}
		text := strings.Join(slices.Concat(view.Plan(plan), warnings), "\n")
		if _, err := fmt.Fprintln(a.env.Stderr, text); err != nil {
			return err
		}
		if err := a.confirm(ctx, "\nThis is not your own machine. Send the request there? [y/N] "); err != nil {
			return err
		}
		warnings = nil // already shown
	}

	attempt, sendErr := service.Send(ctx, plan, true)
	if attempt.ID == "" {
		return sendErr
	}
	// Remember the attempt even if the user pressed Ctrl+C while waiting.
	if err := a.recordAttempt(context.WithoutCancel(ctx), attempt); err != nil {
		warnings = append(warnings, "The request was sent, but the attempt is missing from the history: "+output.Clean(err.Error()))
	}
	if attempt.Status == 0 {
		return errors.Join(a.printWarnings(warnings), sendErr)
	}
	if a.json {
		err = output.JSON(a.env.Stdout, "webhook.replay", toAttemptJSON(attempt), warnings...)
	} else {
		if _, err = fmt.Fprintln(a.env.Stdout, strings.Join(view.Attempt(attempt), "\n")); err == nil {
			err = a.printWarnings(warnings)
		}
	}
	switch {
	case err != nil:
		return err
	case sendErr != nil:
		return sendErr
	case !attempt.Succeeded():
		return fmt.Errorf("%w: it answered %s", errNotAccepted, view.Outcome(attempt))
	}
	return nil
}

func (a *app) replayService(cfg config.Config) replay.Service {
	var resolver replay.Resolver = net.DefaultResolver
	if a.env.Resolver != nil {
		resolver = a.env.Resolver
	}
	return replay.Service{
		Resolver: resolver, AllowedHosts: cfg.Replay.AllowedHosts.Value,
		Redactor: webhook.NewRedactor(cfg.Webhook.RedactHeaders.Value), Timeout: cfg.Replay.Timeout.Value, Now: time.Now,
	}
}

func (a *app) recordAttempt(ctx context.Context, attempt webhook.Attempt) error {
	path, err := a.databasePath()
	if err != nil {
		return err
	}
	s, err := store.Open(ctx, path)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.RecordAttempt(ctx, attempt)
}

// profiles returns the signature profiles whose secret is available.
func (a *app) profiles(cfg config.Config) []signature.Profile {
	var out []signature.Profile
	for _, p := range cfg.Signatures {
		if secret, _ := a.env.LookupEnv(p.SecretEnv); secret != "" {
			out = append(out, signature.Profile{Name: p.Name, Scheme: p.Scheme, Secret: secret})
		}
	}
	return out
}

func (a *app) profile(cfg config.Config, name string) (*signature.Profile, error) {
	for _, p := range a.profiles(cfg) {
		if p.Name == name {
			return &p, nil
		}
	}
	names := make([]string, len(cfg.Signatures))
	for i, p := range cfg.Signatures {
		if p.Name == name {
			return nil, fmt.Errorf("--resign %s: the environment variable %s is not set", name, p.SecretEnv)
		}
		names[i] = p.Name
	}
	if len(names) == 0 {
		return nil, errors.New("--resign needs a profile, but the signatures setting has none")
	}
	return nil, fmt.Errorf("--resign: there is no profile %q (available: %s)", name, strings.Join(names, ", "))
}

// parseHeaders reads 'Name: value' arguments. Errors do not repeat values,
// which may be secret.
func parseHeaders(args []string) (http.Header, error) {
	h := http.Header{}
	for _, arg := range args {
		name, value, ok := strings.Cut(arg, ":")
		if !ok {
			return nil, errors.New("--header must look like 'Name: value'")
		}
		if err := checkOverride(name); err != nil {
			return nil, fmt.Errorf("--header: %w", err)
		}
		if strings.ContainsFunc(value, func(r rune) bool { return r < ' ' && r != '\t' || r == 0x7f }) {
			return nil, fmt.Errorf("--header: the value of %s contains a control character", name)
		}
		h.Add(name, strings.TrimSpace(value))
	}
	return h, nil
}

func checkOverride(name string) error {
	if err := config.CheckHeaderName(name); err != nil {
		return err
	}
	if !replay.CanOverride(name) {
		return fmt.Errorf("%s is managed by the connection and cannot be changed", name)
	}
	return nil
}

type attemptJSON struct {
	ID                string              `json:"id"`
	RequestID         string              `json:"request_id"`
	StartedAt         string              `json:"started_at"`
	DurationMS        int64               `json:"duration_ms"`
	URL               string              `json:"url"`
	Signature         string              `json:"signature"`
	OverriddenHeaders []string            `json:"overridden_headers"`
	Status            *int                `json:"status"`
	Error             *string             `json:"error"`
	Headers           map[string][]string `json:"headers"`
	Body              bodyJSON            `json:"body"`
	BodyTruncated     bool                `json:"body_truncated"`
}

func toAttemptJSON(a webhook.Attempt) attemptJSON {
	out := attemptJSON{
		ID: a.ID, RequestID: a.RequestID, StartedAt: a.StartedAt.UTC().Format(time.RFC3339Nano), DurationMS: a.Duration.Milliseconds(),
		URL: a.URL, Signature: string(a.Signature), OverriddenHeaders: a.Overridden, Headers: a.Header,
		Body: bodyJSON{"base64", base64.StdEncoding.EncodeToString(a.Body)}, BodyTruncated: a.Truncated,
	}
	if out.OverriddenHeaders == nil {
		out.OverriddenHeaders = []string{}
	}
	if out.Headers == nil {
		out.Headers = map[string][]string{}
	}
	if a.Status != 0 {
		out.Status = &a.Status
	}
	if a.Error != "" {
		out.Error = &a.Error
	}
	return out
}

type historyResult struct {
	RequestID string        `json:"request_id"`
	Attempts  []attemptJSON `json:"attempts"`
}

func (a *app) webhookHistoryCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "history <id>",
		Short: "Show where a captured request was sent",
		Args:  oneID,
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
			id, err := s.Resolve(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			attempts, err := s.Attempts(cmd.Context(), id)
			if err != nil {
				return err
			}
			if a.json {
				res := historyResult{id, make([]attemptJSON, 0, len(attempts))}
				for _, at := range attempts {
					res.Attempts = append(res.Attempts, toAttemptJSON(at))
				}
				return output.JSON(a.env.Stdout, "webhook.history", res)
			}
			if len(attempts) == 0 {
				_, err := fmt.Fprintf(a.env.Stdout, "Request %s has not been replayed or forwarded.\n", id)
				return err
			}
			var b strings.Builder
			tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "SENT\tTOOK\tSIGNATURE\tTO\tRESULT")
			for _, at := range attempts {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", view.Time(at.StartedAt), view.Duration(at.Duration), at.Signature,
					view.Shorten(output.Clean(at.URL), 60), view.Outcome(at))
			}
			_ = tw.Flush() // a strings.Builder cannot fail
			_, err = fmt.Fprint(a.env.Stdout, b.String())
			return err
		},
	}
}

type exportFlags struct {
	format, to, output string
	includeSecrets     bool
}

func (a *app) webhookExportCommand() *cobra.Command {
	var f exportFlags
	cmd := &cobra.Command{
		Use:   "export <id>",
		Short: "Write a captured request as a curl command or JSON",
		Args:  oneID,
		RunE:  func(cmd *cobra.Command, args []string) error { return a.runExport(cmd, args[0], f) },
	}
	cmd.Flags().StringVar(&f.format, "format", "curl", "curl or json")
	cmd.Flags().StringVar(&f.to, "to", "", "URL for the curl command (default: replay.default_destination, or the local listener)")
	cmd.Flags().StringVar(&f.output, "output", "", "write to this new file instead")
	cmd.Flags().BoolVar(&f.includeSecrets, "include-secrets", false, "keep credentials and signatures")
	return cmd
}

func (a *app) runExport(cmd *cobra.Command, id string, f exportFlags) error {
	asJSON := f.format == "json"
	changed := cmd.Flags().Changed
	switch {
	case !asJSON && f.format != "curl":
		return usageError{fmt.Errorf("--format: unknown format %q (use curl or json)", f.format)}
	case a.json && changed("format") && !asJSON:
		return usageError{errors.New("use either --json or --format curl, not both")}
	case changed("output") && f.output == "":
		return usageError{errors.New("--output needs a file name")}
	}
	asJSON = asJSON || a.json
	if asJSON && changed("to") {
		return usageError{errors.New("--to applies only to curl commands")}
	}
	cfg, _, err := a.load(cmd)
	if err != nil {
		return err
	}
	r, err := a.find(cmd, id)
	if err != nil {
		return err
	}
	redact := webhook.NewRedactor(cfg.Webhook.RedactHeaders.Value)
	if !f.includeSecrets {
		r.Header, r.Target = redact.Header(r.Header), redact.Target(r.Target)
	}

	files := newFiles{}
	defer files.discard()
	var text strings.Builder
	if asJSON {
		if err := output.JSON(&text, "webhook.export", toRequestJSON(r, !f.includeSecrets)); err != nil {
			return err
		}
	} else {
		url, err := exportURL(cfg, r, f.to)
		if err != nil {
			return err
		}
		if !f.includeSecrets {
			url = redact.Target(url)
		}
		bodyFile := ""
		if f.output != "" && export.NeedsFile(r.Body) {
			// An absolute path, so that the command works from any directory.
			if bodyFile, err = filepath.Abs(f.output + ".body"); err != nil {
				return err
			}
			if err := files.write(bodyFile, r.Body); err != nil {
				return err
			}
		}
		command, err := export.Curl(r, url, bodyFile)
		if errors.Is(err, export.ErrNeedsFile) {
			return usageError{err}
		}
		if err != nil {
			return err
		}
		text.WriteString(command + "\n")
	}

	switch {
	case f.output != "":
		if err := files.write(f.output, []byte(text.String())); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(a.env.Stderr, "Wrote %s\n", output.Clean(strings.Join(files, " and "))); err != nil {
			return err
		}
	case a.env.StdoutTerminal && output.CleanLines(text.String()) != text.String():
		return errUnsafeOutput
	default:
		if _, err := fmt.Fprint(a.env.Stdout, text.String()); err != nil {
			return err
		}
	}
	files = nil // keep them
	note := "Credentials and signatures were replaced. The body was not checked for secrets."
	if f.includeSecrets {
		note = "This contains the original credentials. Take care where you share it."
	}
	return a.printWarnings([]string{note})
}

// exportURL never uses the captured Host, which its sender chose.
func exportURL(cfg config.Config, r webhook.Request, to string) (string, error) {
	if to == "" {
		to = cfg.Replay.DefaultDestination.Value
	}
	if to == "" {
		to = "http://" + net.JoinHostPort(cfg.Webhook.Host.Value, strconv.Itoa(cfg.Webhook.Port.Value))
	}
	u, err := replay.ParseURL(to)
	if err != nil {
		return "", err
	}
	return u.Scheme + "://" + u.Host + replay.Target(u, r.Target), nil
}

// newFiles are files that an export has created so far.
type newFiles []string

// write creates a private file. It never replaces an existing one.
func (n *newFiles) write(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return usageError{fmt.Errorf("--output: %s already exists", path)}
	}
	if err != nil {
		return fmt.Errorf("write export: %w", err)
	}
	*n = append(*n, path)
	_, err = f.Write(data)
	if err := errors.Join(err, f.Close()); err != nil {
		return fmt.Errorf("write export: %w", err)
	}
	return nil
}

// discard removes the files after a failure.
func (n *newFiles) discard() {
	for _, path := range *n {
		_ = os.Remove(path)
	}
}

// tuiRequests gives the interactive screen access to captured requests. It
// opens the database each time, because a listener may create it later.
type tuiRequests struct {
	app *app
}

func (t tuiRequests) open(ctx context.Context) (*store.Store, error) {
	path, err := t.app.databasePath()
	if err != nil {
		return nil, err
	}
	return store.Open(ctx, path)
}

func (t tuiRequests) List(ctx context.Context, limit int) ([]webhook.Summary, error) {
	s, err := t.open(ctx)
	if errors.Is(err, store.ErrNoDatabase) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer s.Close()
	return s.List(ctx, store.Filter{Limit: limit})
}

func (t tuiRequests) Get(ctx context.Context, id string) (webhook.Request, error) {
	s, err := t.open(ctx)
	if err != nil {
		return webhook.Request{}, err
	}
	defer s.Close()
	return s.Get(ctx, id)
}

func (t tuiRequests) RecordAttempt(ctx context.Context, a webhook.Attempt) error {
	return t.app.recordAttempt(ctx, a)
}
