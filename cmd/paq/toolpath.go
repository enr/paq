package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"

	"github.com/enr/paq/internal/config"
	"github.com/enr/paq/internal/state"
	"github.com/enr/paq/internal/ui"
)

// toolPathDir returns the directory to have on PATH for the shell to find
// rec's executables, or "" when paq cannot tell. A directory install with
// links is reached through them.
func toolPathDir(rec state.InstalledApp) string {
	if rec.Kind == "dir" && len(rec.Links) > 0 {
		return filepath.Dir(rec.Links[0])
	}
	dir := execBinDir(rec)
	if rec.Kind == "dir" && rec.PathDir == "" && dir == rec.Dest {
		return "" // no path_dir and no bin/: not worth a wrong suggestion
	}
	return dir
}

// toolsByPathDir returns the names of the installed tools by toolPathDir.
func toolsByPathDir() map[string][]string {
	st, err := state.Load()
	if err != nil {
		return nil
	}
	dirs := make(map[string][]string)
	for _, rec := range st.Packages {
		if dir := toolPathDir(rec); dir != "" && !slices.Contains(dirs[dir], rec.Name) {
			dirs[dir] = append(dirs[dir], rec.Name)
		}
	}
	return dirs
}

// warnNewPathDirs runs action, which installs tools, and then warns about each
// directory it put the first tool in that the shell does not search. Local
// mode keeps the tools off PATH by design.
func warnNewPathDirs(action func() error) error {
	if localMode() {
		return action()
	}
	before := toolsByPathDir()
	err := action()
	after := toolsByPathDir()
	var dirs []string
	for dir := range after {
		if _, known := before[dir]; !known && !inPath(dir) {
			dirs = append(dirs, dir)
		}
	}
	if len(dirs) == 0 {
		return err
	}
	sort.Strings(dirs)
	binDir := ""
	if userCfg, cfgErr := config.LoadUserConfig(); cfgErr == nil {
		binDir, _ = resolveBinDir(userCfg.Defaults)
	}
	for _, dir := range dirs {
		ui.Warn("%s: %s is NOT in PATH, your shell will not find the executables there", strings.Join(after[dir], ", "), dir)
		ui.Hint("%s, or use `paq exec %s -- <command>`", addToPathHint(dir, dir == binDir), after[dir][0])
	}
	return err
}

// toolsOffPath lists, as "name → dir", the installed tools whose directory is
// not on PATH, leaving out those in binDir, which doctor checks on its own.
func toolsOffPath(binDir string) []string {
	if localMode() {
		return nil
	}
	var off []string
	for dir, names := range toolsByPathDir() {
		if _, err := os.Stat(dir); err != nil || dir == binDir || inPath(dir) {
			continue
		}
		off = append(off, fmt.Sprintf("%s → %s", strings.Join(names, ", "), dir))
	}
	sort.Strings(off)
	return off
}

// inPath reports whether dir, an absolute path, is an entry of PATH, however
// it is spelled there (trailing slash, symlink, letter case on Windows).
func inPath(dir string) bool {
	dirInfo, dirErr := os.Stat(dir)
	for _, entry := range filepath.SplitList(os.Getenv("PATH")) {
		if !filepath.IsAbs(entry) {
			continue
		}
		clean := filepath.Clean(entry)
		if clean == filepath.Clean(dir) || runtime.GOOS == "windows" && strings.EqualFold(clean, filepath.Clean(dir)) {
			return true
		}
		if dirErr != nil {
			continue
		}
		if info, err := os.Stat(entry); err == nil && os.SameFile(info, dirInfo) {
			return true
		}
	}
	return false
}

// addToPathHint tells how to put dir on PATH. isBinDir says that it is the
// default bin directory, the only one `paq doctor --fix` takes care of.
func addToPathHint(dir string, isBinDir bool) string {
	if runtime.GOOS == "windows" {
		if isBinDir {
			return "run `paq doctor --fix` to add it to your user PATH"
		}
		return fmt.Sprintf("add %s to your user PATH", dir)
	}
	return fmt.Sprintf("add `export PATH=\"%s:$PATH\"` to your shell profile", dir)
}
