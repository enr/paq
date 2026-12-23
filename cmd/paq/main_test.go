package main

import (
	"fmt"
	"os"
	"os/exec"
	"testing"
)

// runMainEnv makes the test binary run paq's main instead of the tests, for
// what can only be observed from outside the process (signals, exec).
const runMainEnv = "PAQ_TEST_RUN_MAIN"

// paqCommand returns a command running paq with args in a separate process.
func paqCommand(args ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), runMainEnv+"=1")
	return cmd
}

// TestMain points the config home at an empty temp dir: commands such as
// uninstall edit the user manifest, and a test that doesn't set up its own must
// never reach the developer's real one.
func TestMain(m *testing.M) {
	if os.Getenv(runMainEnv) != "" {
		main()
		os.Exit(0)
	}
	dir, err := os.MkdirTemp("", "paq-test-config-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "create config home:", err)
		os.Exit(1)
	}
	os.Setenv("XDG_CONFIG_HOME", dir)
	os.Setenv("APPDATA", dir)
	os.Unsetenv("PAQ_CONFIG")
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
