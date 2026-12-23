package main

import (
	"errors"
	"os"
	"os/exec"
)

// runCommand runs the command at path and waits for it. Windows cannot
// replace a process, but delivers a console's Ctrl-C to the command too.
func runCommand(path string, argv []string) error {
	child := exec.Command(path, argv[1:]...)
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := child.Run()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return childExitError{code: exitErr.ExitCode()}
	}
	return err
}
