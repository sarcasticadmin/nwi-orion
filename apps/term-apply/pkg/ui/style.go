package ui

import (
	"fmt"

	"charm.land/bubbles/v2/textinput"
	"charm.land/lipgloss/v2"
)

var (
	focusedStyle        = lipgloss.NewStyle().Foreground(lipgloss.Color("#3FE0D0"))
	blurredStyle        = lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	noStyle             = lipgloss.NewStyle()
	helpStyle           = blurredStyle
	cursorModeHelpStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))

	focusedButton = focusedStyle.Render("[ Submit ]")
	blurredButton = fmt.Sprintf("[ %s ]", blurredStyle.Render("Submit"))
)

func checkbox(label string, checked bool, focused bool) string {
	var result = ""
	if checked {
		result = fmt.Sprintf("[x] %s", label)
	} else {
		result = fmt.Sprintf("[ ] %s", label)
	}

	if focused {
		return focusedStyle.Render(result)
	}
	return result
}

// inputStyles mirrors the v1 look: the focused input is teal, blurred inputs
// are unstyled.
func inputStyles() textinput.Styles {
	s := textinput.DefaultDarkStyles()
	s.Focused.Prompt = focusedStyle
	s.Focused.Text = focusedStyle
	s.Blurred.Prompt = noStyle
	s.Blurred.Text = noStyle
	s.Cursor.Color = focusedStyle.GetForeground()
	return s
}

// cursorMode replaces bubbles v1's textinput.CursorMode, which v2 dropped.
type cursorMode int

const (
	cursorBlink cursorMode = iota
	cursorStatic
	cursorHide
)

func (c cursorMode) String() string {
	return [...]string{"blink", "static", "hidden"}[c]
}

func (c cursorMode) next() cursorMode {
	return (c + 1) % (cursorHide + 1)
}

func (c cursorMode) apply(t *textinput.Model) {
	s := t.Styles()
	s.Cursor.Blink = c == cursorBlink
	t.SetStyles(s)
	// Without the virtual cursor, and with no real cursor placed in the
	// view, the cursor is hidden.
	t.SetVirtualCursor(c != cursorHide)
}
