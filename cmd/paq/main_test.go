package main

import (
	"fmt"
	"os"
	"testing"
)

// TestMain points the config home at an empty temp dir: commands such as
// uninstall edit the user manifest, and a test that doesn't set up its own must
// never reach the developer's real one.
func TestMain(m *testing.M) {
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
