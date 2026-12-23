package main

import (
	"strings"
	"testing"
)

// A mistyped subcommand must not pass for a success in a script.
func TestUnknownSubcommandIsAUsageError(t *testing.T) {
	for _, args := range [][]string{{"registry", "nosuch"}, {"lock", "nosuch"}, {"config", "nosuch"}} {
		cmd := paqCommand(args...)
		out, _ := cmd.CombinedOutput()
		if got := cmd.ProcessState.ExitCode(); got != exitUsage || !strings.Contains(string(out), "unknown command") {
			t.Errorf("paq %v: exit code %d, want %d\n%s", args, got, exitUsage, out)
		}
	}
	if out, err := paqCommand("registry").Output(); err != nil || !strings.Contains(string(out), "Available Commands") {
		t.Errorf("paq registry: err %v, want its help\n%s", err, out)
	}
}

// Every visible command belongs to a group of the help.
func TestCommandsAreGrouped(t *testing.T) {
	for _, c := range rootCmd.Commands() {
		if !c.Hidden && c.GroupID == "" {
			t.Errorf("command %q has no help group", c.Name())
		}
	}
	if cmd, _, err := rootCmd.Find([]string{"import"}); err != nil || cmd != addCmd {
		t.Errorf("`paq import` = %v (err %v), want the alias of `paq add`", cmd, err)
	}
}
