package tui

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// size is the terminal's size, with ways to fit text into it.
type size struct{ width, height int }

func (s size) clip(text string) string {
	return lipgloss.NewStyle().MaxWidth(max(1, s.width)).Render(text)
}

func (s size) wrap(text string) []string {
	return strings.Split(lipgloss.Wrap(text, max(1, s.width), " "), "\n")
}

func (s size) wrapAll(lines []string) []string {
	var out []string
	for _, l := range lines {
		out = append(out, s.wrap(l)...)
	}
	return out
}

// page is what a screen shows.
type page struct {
	title    string
	body     func(space int) []string // given the number of lines available
	question string                   // to confirm with y
	message  string
	help     string
}

func (s size) render(p page) tea.View {
	header := []string{s.clip(titleStyle.Render(p.title)), ""}

	// The footer holds what the user must not miss, so it is never cut.
	footer := []string{""}
	if p.question != "" {
		footer = append(footer, s.wrap(dangerStyle.Render(p.question+" [y/N]"))...)
	}
	if p.message != "" {
		footer = append(footer, s.wrap(p.message)...)
	}
	footer = append(footer, s.wrap(faintStyle.Render(p.help))...)

	space := max(1, s.height-len(header)-len(footer))
	body := p.body(space)
	if len(body) > space {
		body = append(body[:space-1:space-1], "...")
	}
	v := tea.NewView(strings.Join(slices.Concat(header, body, footer), "\n"))
	v.AltScreen = true
	return v
}
