package tui

import (
	"context"

	tea "charm.land/bubbletea/v2"
)

// root switches between the two halves of the interface.
type root struct {
	ports    model
	webhooks webhooks
	second   bool // whether webhooks are shown
}

func newRoot(ctx context.Context, o Options) root {
	return root{ports: newModel(ctx, o), webhooks: newWebhooks(ctx, o.Webhooks)}
}

func (r root) Init() tea.Cmd { return r.ports.Init() }

func (r root) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if key, ok := msg.(tea.KeyPressMsg); ok {
		switch {
		case key.String() == "tab" && !r.second && r.ports.screen == screenList:
			r.second = true
			var cmd tea.Cmd
			r.webhooks, cmd = r.webhooks.open()
			return r, cmd
		case key.String() == "tab" && r.second && r.webhooks.screen == hooksList:
			r.second = false
			r.webhooks = r.webhooks.close()
			return r, nil
		case r.second:
			return r.toWebhooks(msg)
		}
		return r.toPorts(msg)
	}
	// Anything else may belong to either: results can arrive after switching.
	next, first := r.toPorts(msg)
	next, second := next.(root).toWebhooks(msg)
	return next, tea.Batch(first, second)
}

func (r root) toPorts(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := r.ports.Update(msg)
	r.ports = next.(model)
	return r, cmd
}

func (r root) toWebhooks(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := r.webhooks.Update(msg)
	r.webhooks = next.(webhooks)
	return r, cmd
}

func (r root) View() tea.View {
	if r.second {
		return r.webhooks.View()
	}
	return r.ports.View()
}
