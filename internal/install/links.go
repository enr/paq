package install

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/enr/paq/internal/config"
	"github.com/enr/paq/internal/state"
)

// checkLinks validates a recipe's links: each is a path relative to dest, so
// links only make sense for a directory install.
func checkLinks(spec config.Spec) error {
	if len(spec.Links) == 0 {
		return nil
	}
	if spec.Extract != "" || len(spec.Binaries) > 0 {
		return fmt.Errorf("'links' only applies to directory installs (no 'extract' or 'binaries')")
	}
	for _, l := range spec.Links {
		if clean := filepath.Clean(filepath.FromSlash(l)); clean == "." || !insideDest(clean) {
			return fmt.Errorf("links entry %q must be a path inside the install directory", l)
		}
	}
	return nil
}

// checkPathDir validates a recipe's path_dir: like links, a path relative to
// dest that only makes sense for a directory install. "." is dest itself.
func checkPathDir(spec config.Spec) error {
	if spec.PathDir == "" {
		return nil
	}
	if spec.Extract != "" || len(spec.Binaries) > 0 {
		return fmt.Errorf("'path_dir' only applies to directory installs (no 'extract' or 'binaries')")
	}
	if !insideDest(filepath.Clean(filepath.FromSlash(spec.PathDir))) {
		return fmt.Errorf("path_dir %q must be a path inside the install directory", spec.PathDir)
	}
	return nil
}

// insideDest reports whether clean, a cleaned path, stays inside the
// directory it is joined to.
func insideDest(clean string) bool {
	return !filepath.IsAbs(clean) && filepath.VolumeName(clean) == "" && !strings.HasPrefix(clean, string(filepath.Separator)) &&
		clean != ".." && !strings.HasPrefix(clean, ".."+string(filepath.Separator))
}

// createLinks symlinks each of the recipe's links (paths inside dest) into
// binDir, under their base name, and returns the links in place. An existing
// path is replaced only when it is a symlink paq created for some installed
// app; anything else is left alone with a warning. Windows gets no links yet.
func createLinks(links []string, dest, binDir string, warn func(string)) ([]string, error) {
	if len(links) == 0 {
		return nil, nil
	}
	if runtime.GOOS == "windows" {
		warn(fmt.Sprintf("links are not supported on Windows yet: add %s to PATH, or use `paq exec`", filepath.Join(dest, filepath.Dir(filepath.FromSlash(links[0])))))
		return nil, nil
	}
	st, err := state.Load()
	if err != nil {
		return nil, fmt.Errorf("load state: %w", err)
	}
	managed := make(map[string]bool)
	for _, rec := range st.Packages {
		for _, l := range rec.Links {
			managed[filepath.Clean(l)] = true
		}
	}
	if err := os.MkdirAll(binDir, 0755); err != nil {
		return nil, fmt.Errorf("create bin dir: %w", err)
	}
	var created []string
	for _, l := range links {
		target := filepath.Join(dest, filepath.FromSlash(l))
		if _, err := os.Stat(target); err != nil {
			warn(fmt.Sprintf("not linking %s: %v", l, err))
			continue
		}
		link := filepath.Join(binDir, filepath.Base(target))
		if info, err := os.Lstat(link); err == nil {
			cur, _ := os.Readlink(link)
			isLink := info.Mode()&os.ModeSymlink != 0
			if isLink && cur == target {
				created = append(created, link)
				continue
			}
			if !isLink || !managed[link] {
				warn(fmt.Sprintf("not linking %s: %s already exists and was not created by paq", l, link))
				continue
			}
			if err := os.Remove(link); err != nil {
				return created, fmt.Errorf("replace link %s: %w", link, err)
			}
		}
		if err := os.Symlink(target, link); err != nil {
			return created, fmt.Errorf("create link %s: %w", link, err)
		}
		created = append(created, link)
	}
	return created, nil
}
