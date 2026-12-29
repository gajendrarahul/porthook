package tui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/gajendrarahul/porthook/internal/webhook"
	"github.com/gajendrarahul/porthook/internal/webhook/replay"
	"github.com/gajendrarahul/porthook/internal/webhook/signature"
)

type requests struct {
	list     []webhook.Request // newest first
	err      error
	attempts []webhook.Attempt
}

func (r *requests) List(context.Context, int) ([]webhook.Summary, error) {
	var out []webhook.Summary
	for _, q := range r.list {
		out = append(out, q.Summary)
	}
	return out, r.err
}

func (r *requests) Get(_ context.Context, id string) (webhook.Request, error) {
	for _, q := range r.list {
		if q.ID == id {
			return q, nil
		}
	}
	return webhook.Request{}, webhook.ErrNotFound
}

func (r *requests) RecordAttempt(_ context.Context, a webhook.Attempt) error {
	r.attempts = append(r.attempts, a)
	return r.err
}

func captured(id string) webhook.Request {
	return webhook.Request{
		Summary: webhook.Summary{ID: id, Method: "POST", Target: "/" + id + "?token=hunter2"},
		Header:  http.Header{"Stripe-Signature": {"t=1,v1=00"}, "Authorization": {"hunter2"}}, Body: []byte("\x1b[2J" + strings.Repeat("line\n", 50) + "end"),
	}
}

func startHooks(t *testing.T, r *requests, to string) *ui {
	w, cmd := newWebhooks(t.Context(), Webhooks{
		Requests: r, Destination: to, Replay: replay.Service{Timeout: time.Second, Now: time.Now},
		Profiles: []signature.Profile{{Name: "p", Scheme: signature.Stripe, Secret: "s"}},
	}).open()
	u := &ui{t, w}
	u.run(cmd)
	return u
}

func TestWebhookStates(t *testing.T) {
	startHooks(t, &requests{}, "").see("Start capturing in another terminal")
	startHooks(t, &requests{err: errors.New("boom")}, "").see("Could not read webhooks: boom")
	u := startHooks(t, &requests{list: []webhook.Request{captured("one")}}, "")
	u.press("p")
	u.see("Set replay.default_destination")
}

func TestWebhookDetail(t *testing.T) {
	u := startHooks(t, &requests{list: []webhook.Request{captured("one")}}, "")
	u.see("/one?token=[redacted]")
	u.press("enter")
	u.see("Request one", "Authorization: [redacted]", "stripe, not valid")
	for range 100 {
		u.press("down")
	}
	u.see("end")
	if v := u.m.View().Content; strings.Contains(v, "hunter2") || strings.Contains(v, "\x1b[2J") {
		t.Errorf("unsafe: %q", v)
	}
	u.press("esc")
	u.see("RECEIVED")
}

func TestWebhookReplay(t *testing.T) {
	var got []*http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r)
		w.WriteHeader(202)
	}))
	defer srv.Close()
	r := &requests{list: []webhook.Request{captured("one"), captured("two")}}
	u := startHooks(t, r, srv.URL)
	u.press("down", "p")
	u.see("POST request two", srv.URL, "more than 5 minutes old", "Send this request?")
	for _, no := range []string{"n", "enter", "esc", "q", "p"} {
		u.press(no)
		u.see("Nothing was sent")
		u.press("p")
	}
	if len(got) != 0 {
		t.Fatal("sent without a yes")
	}
	u.press("y")
	u.see("202 Accepted")
	if len(got) != 1 || got[0].RequestURI != "/two?token=hunter2" || len(r.attempts) != 1 || r.attempts[0].RequestID != "two" {
		t.Errorf("received %v, recorded %+v", got, r.attempts)
	}
	u.press("esc", "s")
	u.see("resigned")
	u.press("y")
	if got[1].Header.Get("Stripe-Signature") == "t=1,v1=00" {
		t.Error("not signed again")
	}
}

func TestWebhookReplayToOtherMachine(t *testing.T) {
	u := startHooks(t, &requests{list: []webhook.Request{captured("one")}}, "http://10.0.0.1")
	u.press("p")
	u.see("This is not your own machine", "Credentials are not sent", "looks like a secret")
	u = startHooks(t, &requests{list: []webhook.Request{captured("one")}}, "http://169.254.169.254")
	u.press("p")
	u.see("blocked", "replay.default_destination")
}

func TestNewRequestDoesNotMoveSelection(t *testing.T) {
	r := &requests{list: []webhook.Request{captured("one")}}
	u := startHooks(t, r, "")
	r.list = []webhook.Request{captured("new"), captured("one")}
	u.press("r")
	if w := u.m.(webhooks); w.cursor != 1 {
		t.Errorf("cursor moved to %s", w.list[w.cursor].ID)
	}
}

func TestSwitchingTabs(t *testing.T) {
	s := &system{}
	r := newRoot(t.Context(), Options{Webhooks: Webhooks{Requests: &requests{}, Refresh: time.Hour}})
	r.ports.o.Service.System = s
	u := &ui{t, r}
	u.run(r.Init())
	var cmd tea.Cmd
	tab := tea.KeyPressMsg{Code: tea.KeyTab}
	u.m, cmd = u.m.Update(tab)
	u.m, cmd = u.m.Update(cmd()) // the list arrives and the next refresh is planned
	u.see("Porthook - webhooks", "No captured requests")
	if cmd == nil {
		t.Error("no refresh planned")
	}
	old := hooksTick{u.m.(root).webhooks.loadID}
	u.m, _ = u.m.Update(tab)
	u.see("Porthook - common ports")
	if _, cmd := u.m.Update(old); cmd != nil {
		t.Error("still refreshing in the background")
	}
	u.m, _ = u.m.Update(tea.WindowSizeMsg{Width: 40, Height: 10})
	if r := u.m.(root); r.ports.width != 40 || r.webhooks.width != 40 {
		t.Error("size not passed on")
	}
}
