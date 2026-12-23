package ui

import (
	"os"

	"github.com/charmbracelet/lipgloss"
	"golang.org/x/term"
)

// Config contains the global UX settings, set from flags/env at startup.
type Config struct {
	NoColor bool
	JSON    bool
	Quiet   bool
	Verbose bool
	Debug   bool
}

// Global is the current UX configuration, read by root.go before running commands.
var Global Config

// IsTTY returns true if stdout is connected to an interactive terminal.
func IsTTY() bool {
	return term.IsTerminal(int(os.Stdout.Fd()))
}

// IsColorEnabled returns true if colors are enabled on stdout
// (TTY present, NO_COLOR not set, --no-color not specified).
func IsColorEnabled() bool {
	return colorEnabled(os.Stdout)
}

// colorEnabled is IsColorEnabled for out: stdout and stderr can go to
// different places, only one of them a terminal.
func colorEnabled(out *os.File) bool {
	if Global.NoColor {
		return false
	}
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	return isTerminal(out)
}

// isTerminal reports whether f is a terminal. A variable so tests can simulate
// one.
var isTerminal = func(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }

// styled renders text in style with the colors out supports: lipgloss's default
// renderer only looks at stdout.
func styled(out *os.File, style lipgloss.Style, text string) string {
	if out == os.Stdout {
		return style.Render(text)
	}
	return style.Renderer(lipgloss.NewRenderer(out)).Render(text)
}
