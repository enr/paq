//go:build !windows

package main

import (
	"os"
	"syscall"
)

// runCommand replaces the paq process with the command at path. The command
// then receives every signal itself: a paq waiting for it would have to
// forward them, and a supervisor's SIGTERM would otherwise stop only paq.
// Returns only on failure.
func runCommand(path string, argv []string) error {
	return syscall.Exec(path, argv, os.Environ())
}
