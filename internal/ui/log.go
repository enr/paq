package ui

import (
	"fmt"
	"os"

	"github.com/charmbracelet/lipgloss"
)

// Styles for the different message types. The symbol and text share the same
// color so the outcome is readable at a glance: green = ok, red = error,
// yellow = warning.
var (
	stepStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("14"))            // cyan
	okStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("10")).Bold(true) // green
	failStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("9")).Bold(true)  // red
	warnStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("11")).Bold(true) // yellow
	hintStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("12"))            // blue
	infoStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))             // gray
	debugStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))             // gray (body)
	// debugTagStyle colors the "[debug]" tag in bright magenta so the level
	// stands out immediately from the message's gray text.
	debugTagStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("13")).Bold(true)
	// Styles for the key/value rows of diagnostics (e.g. `doctor`): key in
	// neutral bold and aligned, value in cyan, so label and content are
	// distinguishable at a glance.
	fieldKeyStyle = lipgloss.NewStyle().Bold(true).Width(14)             // label
	fieldValStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("14")) // cyan (value)
)

// render formats "<symbol> <text>" for out, coloring both when colors are
// enabled there, otherwise returns the plain-text version.
func render(out *os.File, style lipgloss.Style, symbol, text string) string {
	if colorEnabled(out) {
		return styled(out, style, symbol+" "+text)
	}
	return symbol + " " + text
}

// Step prints an in-progress step message (e.g. "Downloading rg...").
// Suppressed with --quiet. In --json mode it is written to stderr to avoid
// polluting stdout with non-JSON text.
func Step(msg string, args ...any) {
	if Global.Quiet {
		return
	}
	out := os.Stdout
	if Global.JSON {
		out = os.Stderr
	}
	fmt.Fprintln(out, render(out, stepStyle, "→", fmt.Sprintf(msg, args...)))
}

// Notice prints a plain sentence in place of an empty result (e.g. "No tools
// installed.") on stdout. Suppressed with --quiet.
func Notice(msg string, args ...any) {
	if Global.Quiet {
		return
	}
	fmt.Printf(msg+"\n", args...)
}

// OK prints a success message (green).
// In --json mode it is written to stderr to avoid polluting stdout.
func OK(msg string, args ...any) {
	if Global.Quiet {
		return
	}
	out := os.Stdout
	if Global.JSON {
		out = os.Stderr
	}
	fmt.Fprintln(out, render(out, okStyle, "✓", fmt.Sprintf(msg, args...)))
}

// renderField formats a key/value row "<symbol> <key>: <value> <note>":
// the symbol is colored by the status (symStyle), the key in bold, the value
// in cyan and any note in gray. Without colors returns aligned plain text.
func renderField(out *os.File, symStyle lipgloss.Style, symbol, label, value, note string) string {
	if !colorEnabled(out) {
		line := fmt.Sprintf("%s %-14s %s", symbol, label+":", value)
		if note != "" {
			line += " " + note
		}
		return line
	}
	line := styled(out, symStyle, symbol) + " " + styled(out, fieldKeyStyle, label+":") + " " + styled(out, fieldValStyle, value)
	if note != "" {
		line += " " + styled(out, dimStyle, note)
	}
	return line
}

// OKField prints a diagnostic row "✓ key: value" (green).
// Like OK: on stdout, suppressed with --quiet, on stderr in --json mode.
func OKField(label, value string) {
	if Global.Quiet {
		return
	}
	out := os.Stdout
	if Global.JSON {
		out = os.Stderr
	}
	fmt.Fprintln(out, renderField(out, okStyle, "✓", label, value, ""))
}

// InfoField prints a diagnostic row "· key: value (note)" (gray) for something
// neither wrong nor confirmed. Like OKField.
func InfoField(label, value, note string) {
	if Global.Quiet {
		return
	}
	out := os.Stdout
	if Global.JSON {
		out = os.Stderr
	}
	fmt.Fprintln(out, renderField(out, infoStyle, "·", label, value, note))
}

// WarnField prints a diagnostic row "! key: value (note)" (yellow) to
// stderr; the note is in gray and can be empty. Like Warn, not gated by --quiet.
func WarnField(label, value, note string) {
	fmt.Fprintln(os.Stderr, renderField(os.Stderr, warnStyle, "!", label, value, note))
}

// Fail prints an error message to stderr (red).
func Fail(msg string, args ...any) {
	fmt.Fprintln(os.Stderr, render(os.Stderr, failStyle, "✗", fmt.Sprintf(msg, args...)))
}

// Warn prints a visible warning to stderr (yellow).
// Unlike Info it is not gated by --verbose: it's used for security warnings
// (e.g. a tool installed without integrity verification) that must stay visible.
func Warn(msg string, args ...any) {
	fmt.Fprintln(os.Stderr, render(os.Stderr, warnStyle, "!", fmt.Sprintf(msg, args...)))
}

// Hint prints a suggestion to stderr (blue): guidance on how to resolve the
// error just shown. Suppressed with --quiet.
func Hint(msg string, args ...any) {
	if Global.Quiet {
		return
	}
	fmt.Fprintln(os.Stderr, render(os.Stderr, hintStyle, "↪", "hint: "+fmt.Sprintf(msg, args...)))
}

// Info prints an informational message (with --verbose or --debug).
// In --json mode it is written to stderr to avoid polluting stdout.
func Info(msg string, args ...any) {
	if !Global.Verbose && !Global.Debug {
		return
	}
	out := os.Stdout
	if Global.JSON {
		out = os.Stderr
	}
	fmt.Fprintln(out, render(out, infoStyle, "·", fmt.Sprintf(msg, args...)))
}

// Debug prints detailed diagnostics to stderr (with --debug): shows internal
// steps (resolved URLs, temp paths, hashes, ...) to understand what paq is doing.
func Debug(msg string, args ...any) {
	if !Global.Debug {
		return
	}
	text := fmt.Sprintf(msg, args...)
	if colorEnabled(os.Stderr) {
		fmt.Fprintln(os.Stderr, styled(os.Stderr, debugTagStyle, "[debug]")+" "+styled(os.Stderr, debugStyle, text))
	} else {
		fmt.Fprintln(os.Stderr, "[debug] "+text)
	}
}
