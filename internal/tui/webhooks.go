package tui

import (
	"context"
	"errors"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/gajendrarahul/porthook/internal/config"
	"github.com/gajendrarahul/porthook/internal/output"
	"github.com/gajendrarahul/porthook/internal/view"
	"github.com/gajendrarahul/porthook/internal/webhook"
	"github.com/gajendrarahul/porthook/internal/webhook/replay"
	"github.com/gajendrarahul/porthook/internal/webhook/signature"
)

// maxListed is how many requests are loaded.
const maxListed = 200

// Requests gives access to captured requests.
type Requests interface {
	List(ctx context.Context, limit int) ([]webhook.Summary, error) // newest first
	Get(ctx context.Context, id string) (webhook.Request, error)
	RecordAttempt(ctx context.Context, a webhook.Attempt) error
}

// Webhooks configures the webhook half of the interface.
type Webhooks struct {
	Requests    Requests
	Replay      replay.Service
	Destination string // empty if none is configured
	Profiles    []signature.Profile
	Refresh     time.Duration // between updates of the list; 0 turns them off
}

type hooksScreen int

const (
	hooksList    hooksScreen = iota
	hooksBusy                // waiting for a request, a plan or a response
	hooksText                // a request or a response
	hooksConfirm             // about to replay
)

type (
	hooksListed struct {
		id   int // answers to older questions are ignored
		list []webhook.Summary
		err  error
	}
	hooksTick   struct{ id int }
	hooksLoaded struct {
		request webhook.Request
		err     error
	}
	hooksPlanned struct {
		plan replay.Plan
		err  error
	}
	hooksSent struct {
		attempt           webhook.Attempt
		sendErr, storeErr error
	}
)

type webhooks struct {
	size
	ctx context.Context // for background commands; ends with Run
	o   Webhooks

	screen  hooksScreen
	loadID  int
	loaded  bool
	list    []webhook.Summary
	listErr error
	cursor  int
	message string

	title  string // of the text or the wait
	text   []string
	scroll int
	plan   replay.Plan
}

func newWebhooks(ctx context.Context, o Webhooks) webhooks {
	return webhooks{ctx: ctx, o: o, size: size{80, 24}}
}

// open starts updating the list, and close stops it.
func (w webhooks) open() (webhooks, tea.Cmd) {
	w.message = ""
	return w.reload()
}

func (w webhooks) close() webhooks {
	w.loadID++
	return w
}

func (w webhooks) reload() (webhooks, tea.Cmd) {
	w.loadID++
	ctx, requests, id := w.ctx, w.o.Requests, w.loadID
	return w, func() tea.Msg {
		list, err := requests.List(ctx, maxListed)
		return hooksListed{id, list, err}
	}
}

func (w webhooks) Init() tea.Cmd { return nil }

func (w webhooks) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		w.width, w.height = msg.Width, msg.Height
	case hooksListed:
		if msg.id != w.loadID {
			return w, nil
		}
		w = w.show(msg)
		if w.o.Refresh > 0 {
			id := w.loadID
			return w, tea.Tick(w.o.Refresh, func(time.Time) tea.Msg { return hooksTick{id} })
		}
	case hooksTick:
		if msg.id == w.loadID {
			return w.reload()
		}
	case hooksLoaded:
		if msg.err != nil {
			return w.fail(msg.err), nil
		}
		r := msg.request
		var check *signature.Check
		if c, ok := signature.Inspect(r.Header, r.Body, w.o.Profiles); ok {
			check = &c
		}
		r.Header, r.Target = w.o.Replay.Redactor.Header(r.Header), w.o.Replay.Redactor.Target(r.Target)
		return w.read("Request "+r.ID, view.Request(r, check, w.o.Replay.Now())), nil
	case hooksPlanned:
		if msg.err != nil {
			return w.fail(msg.err), nil
		}
		w.plan, w.screen = msg.plan, hooksConfirm
	case hooksSent:
		if msg.attempt.ID == "" {
			return w.fail(msg.sendErr), nil
		}
		w = w.read("Response", view.Attempt(msg.attempt))
		if msg.storeErr != nil {
			w.message = "The attempt is missing from the history: " + output.Clean(msg.storeErr.Error())
		}
	case tea.KeyPressMsg:
		return w.key(msg.String())
	}
	return w, nil
}

func (w webhooks) fail(err error) webhooks {
	w.screen, w.message = hooksList, "Error: "+output.Clean(err.Error())
	if errors.Is(err, replay.ErrDestination) || errors.Is(err, replay.ErrBlocked) {
		w.message += ". Check replay.default_destination in the config file."
	}
	return w
}

func (w webhooks) read(title string, text []string) webhooks {
	w.screen, w.title, w.text, w.scroll = hooksText, title, text, 0
	return w
}

// show replaces the list. The cursor stays on the same request, so that a new
// one arriving just before a key press is not acted on by mistake.
func (w webhooks) show(msg hooksListed) webhooks {
	w.loaded, w.listErr = true, msg.err
	if msg.err != nil {
		return w
	}
	if w.cursor < len(w.list) {
		id := w.list[w.cursor].ID
		if i := slices.IndexFunc(msg.list, func(s webhook.Summary) bool { return s.ID == id }); i >= 0 {
			w.cursor = i
		}
	}
	w.list = msg.list
	w.cursor = min(w.cursor, max(0, len(w.list)-1))
	return w
}

func (w webhooks) key(key string) (tea.Model, tea.Cmd) {
	if key == "ctrl+c" {
		return w, tea.Quit
	}
	switch w.screen {
	case hooksConfirm:
		if key == "y" {
			w.screen, w.title = hooksBusy, "Waiting for a response..."
			return w, w.send()
		}
		// Any other key is a no, so that a slip never sends anything.
		w.screen, w.message = hooksList, "Cancelled. Nothing was sent."
		return w, nil
	case hooksBusy:
		return w, nil
	case hooksText:
		return w.textKey(key)
	}

	switch key {
	case "q":
		return w, tea.Quit
	case "up", "k":
		w.cursor = max(0, w.cursor-1)
	case "down", "j":
		w.cursor = min(max(0, len(w.list)-1), w.cursor+1)
	case "home", "g":
		w.cursor = 0
	case "end", "G":
		w.cursor = max(0, len(w.list)-1)
	case "r":
		w.message = ""
		return w.reload()
	case "enter", "right":
		if len(w.list) > 0 {
			ctx, requests, id := w.ctx, w.o.Requests, w.list[w.cursor].ID
			w.screen, w.title, w.message = hooksBusy, "Loading...", ""
			return w, func() tea.Msg {
				r, err := requests.Get(ctx, id)
				return hooksLoaded{r, err}
			}
		}
	case "p":
		return w.prepare(false)
	case "s":
		return w.prepare(true)
	}
	return w, nil
}

func (w webhooks) textKey(key string) (tea.Model, tea.Cmd) {
	last := max(0, len(w.wrapAll(w.text))-1)
	switch key {
	case "q":
		return w, tea.Quit
	case "esc", "enter", "left":
		w.screen, w.message = hooksList, ""
	case "up", "k":
		w.scroll = max(0, w.scroll-1)
	case "down", "j":
		w.scroll = min(last, w.scroll+1)
	case "pgup":
		w.scroll = max(0, w.scroll-w.height/2)
	case "pgdown", "space":
		w.scroll = min(last, w.scroll+w.height/2)
	case "home", "g":
		w.scroll = 0
	}
	return w, nil
}

// prepare checks the destination and then asks for confirmation.
func (w webhooks) prepare(resign bool) (tea.Model, tea.Cmd) {
	if len(w.list) == 0 {
		return w, nil
	}
	if w.o.Destination == "" {
		w.message = "Set replay.default_destination in the config file to replay from here, or use \"porthook webhook replay\" with --to."
		return w, nil
	}
	w.screen, w.title, w.message = hooksBusy, "Checking the destination...", ""
	ctx, o, id := w.ctx, w.o, w.list[w.cursor].ID
	return w, func() tea.Msg {
		r, err := o.Requests.Get(ctx, id)
		if err != nil {
			return hooksPlanned{err: err}
		}
		options := replay.Options{To: o.Destination}
		if resign {
			if options.Resign, err = onlyProfile(r, o.Profiles); err != nil {
				return hooksPlanned{err: err}
			}
		}
		plan, err := o.Replay.Prepare(ctx, r, options)
		return hooksPlanned{plan, err}
	}
}

// onlyProfile finds the profile to sign a request with, if there is no doubt.
func onlyProfile(r webhook.Request, profiles []signature.Profile) (*signature.Profile, error) {
	scheme, ok := signature.Detect(r.Header)
	if !ok {
		return nil, errors.New("this request has no signature to replace")
	}
	var found *signature.Profile
	for i, p := range profiles {
		if p.Scheme != scheme {
			continue
		}
		if found != nil {
			return nil, errors.New("several signature profiles fit; choose one with \"porthook webhook replay --resign\"")
		}
		found = &profiles[i]
	}
	if found == nil {
		return nil, errors.New("no " + string(scheme) + " signature profile with a secret is configured")
	}
	return found, nil
}

func (w webhooks) send() tea.Cmd {
	ctx, o, plan := w.ctx, w.o, w.plan
	return func() tea.Msg {
		a, err := o.Replay.Send(ctx, plan, true) // the user has just approved it
		if a.ID == "" {
			return hooksSent{sendErr: err}
		}
		return hooksSent{a, err, o.Requests.RecordAttempt(context.WithoutCancel(ctx), a)}
	}
}

func (w webhooks) View() tea.View {
	p := page{
		title: "Porthook - webhooks", message: w.message, body: w.listView,
		help: "up/down move   enter details   p replay   s re-sign and replay   r refresh   tab ports   q quit",
	}
	switch w.screen {
	case hooksBusy:
		p.body, p.help = func(int) []string { return w.wrapAll([]string{w.title}) }, "ctrl+c quit"
	case hooksConfirm:
		p.question, p.help = "Send this request?", "y yes   any other key no"
		if w.plan.NeedsApproval {
			p.question = "This is not your own machine. Send this request there?"
		}
		p.body = func(int) []string {
			// Warnings come first, so that a long URL cannot hide them.
			lines := view.PlanWarnings(w.plan)
			if len(lines) > 0 {
				lines = append(lines, "")
			}
			return w.wrapAll(append(lines, view.Plan(w.plan)...))
		}
	case hooksText:
		p.title, p.help = "Porthook - "+w.title, "up/down scroll   esc back   q quit"
		p.body = func(int) []string {
			lines := w.wrapAll(w.text)
			return lines[min(w.scroll, len(lines)-1):]
		}
	}
	return w.render(p)
}

func (w webhooks) listView(space int) []string {
	switch {
	case w.listErr != nil:
		return append(w.wrap("Could not read webhooks: "+output.Clean(w.listErr.Error())), "Press r to try again.")
	case !w.loaded:
		return []string{"Loading..."}
	case len(w.list) == 0:
		return w.wrapAll([]string{"No captured requests. Start capturing in another terminal with: porthook webhook listen"})
	}
	lines := []string{w.clip(faintStyle.Render("  " + hookColumns("ID", "RECEIVED", "METHOD", "SIZE", "PATH")))}
	visible := max(1, space-len(lines))
	first := max(0, w.cursor-visible+1)
	for i := first; i < min(len(w.list), first+visible); i++ {
		s := w.list[i]
		line := hookColumns(s.ID, view.Time(s.ReceivedAt), output.Clean(s.Method), config.FormatSize(s.Size),
			output.Clean(w.o.Replay.Redactor.Target(s.Target)))
		if i == w.cursor {
			lines = append(lines, w.clip(selectedStyle.Render("> "+line)))
		} else {
			lines = append(lines, w.clip("  "+line))
		}
	}
	return lines
}

func hookColumns(id, received, method, size, path string) string {
	return pad(id, 14) + pad(received, 21) + pad(method, 8) + pad(size, 11) + path
}
