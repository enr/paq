package main

import (
	"errors"
	"strings"
	"syscall"

	"github.com/enr/paq/internal/verify"
)

// Exit codes returned by the CLI besides 0 (success): they let scripts
// distinguish the most common failure classes without parsing error text. An
// interrupted command exits with 128 + the signal instead, as in a shell.
const (
	exitError      = 1 // generic failure (network, missing config, ...)
	exitUsage      = 2 // wrong CLI usage: unknown flag/command, bad argument count
	exitVulnerable = 3 // paq audit found known vulnerabilities in installed tools
	exitVerify     = 4 // checksum or signature verification failed
	exitPanic      = 5 // bug in paq: main recovered from a panic
)

// usageError is a CLI misuse detected by paq itself rather than by cobra's
// parsing (e.g. incompatible flags): it exits with exitUsage too.
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

// interruptedError is the failure of a command stopped by a signal.
type interruptedError struct {
	err    error
	signal syscall.Signal
}

func (e interruptedError) Error() string { return "interrupted" }
func (e interruptedError) Unwrap() error { return e.err }

// exitCodeName returns the stable name of an exit code, used as the "code" of
// the --json error document.
func exitCodeName(code int) string {
	if code > 128 {
		return "interrupted"
	}
	switch code {
	case exitUsage:
		return "usage"
	case exitVulnerable:
		return "vulnerable"
	case exitVerify:
		return "verification_failed"
	default:
		return "error"
	}
}

// exitCodeFor maps err to a process exit code. Verification failures are
// recognized by verify.ErrVerification, which survives wrapping and any
// rewording of the message. Usage errors still rely on cobra's message
// prefixes, since cobra exposes nothing else to key on.
func exitCodeFor(err error) int {
	if err == nil {
		return 0
	}
	var child childExitError
	if errors.As(err, &child) {
		return child.code
	}
	var interrupted interruptedError
	if errors.As(err, &interrupted) {
		return 128 + int(interrupted.signal)
	}
	switch {
	case isUsageError(err):
		return exitUsage
	case isVerifyError(err):
		return exitVerify
	case errors.Is(err, errVulnerable):
		return exitVulnerable
	default:
		return exitError
	}
}

// isUsageError reports whether err is a usageError or comes from cobra's own flag/argument
// parsing rather than from a command's RunE. Cobra does not tag these
// errors distinctly, so they are recognized by the fixed message prefixes
// it generates (see cobra's args.go and command.go).
func isUsageError(err error) bool {
	if errors.As(err, new(usageError)) {
		return true
	}
	msg := err.Error()
	usagePrefixes := []string{
		"unknown command",
		"unknown flag:",
		"unknown shorthand flag:",
		"flag needs an argument:",
		"accepts ",
		"requires at least",
		"requires at most",
	}
	for _, p := range usagePrefixes {
		if strings.Contains(msg, p) {
			return true
		}
	}
	return false
}

// isVerifyError reports whether err originates from a failed integrity or
// signature check. The pipeline wraps these with %w all the way up (including
// through the aggregate error of a parallel install), so errors.Is finds them
// wherever they are nested.
//
// Note that an artifact paq could not read or a checksum document it could not
// parse are NOT verification failures: the check could not run, which is a
// generic error (exit 1), not "the file does not match" (exit 4).
func isVerifyError(err error) bool {
	return errors.Is(err, verify.ErrVerification)
}
