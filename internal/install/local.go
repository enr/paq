package install

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/enr/paq/internal/config"
	"github.com/enr/paq/internal/template"
)

const fileScheme = "file://"

// isLocalSource reports whether spec, with its platform override applied,
// installs from the local filesystem: the "url" backend with a file:// source.
func isLocalSource(spec config.Spec) bool {
	return spec.Backend == "url" && strings.HasPrefix(spec.Source, fileScheme)
}

// localPath returns the path a file:// URL names, which must be absolute
// (file:///path) or relative to the home directory (file://~/path). The path
// is taken literally: percent-escapes are not decoded.
func localPath(url string) (string, error) {
	path := strings.TrimPrefix(url, fileScheme)
	if strings.HasPrefix(path, "~/") {
		return expandHome(path)
	}
	if !strings.HasPrefix(path, "/") {
		return "", fmt.Errorf("invalid file URL %q: use file:///absolute/path or file://~/path", url)
	}
	if runtime.GOOS == "windows" {
		path = strings.TrimPrefix(path, "/") // file:///C:/path
	}
	return filepath.FromSlash(path), nil
}

// localFile is localPath for a URL that must name an existing regular file.
func localFile(url string) (string, error) {
	path, err := localPath(url)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", fmt.Errorf("%s is a directory: a file:// source must be a file (an executable or an archive)", path)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", path)
	}
	return path, nil
}

// copyLocal copies the file a file:// URL names to a temp file, which the
// caller removes after use, like a download.ToTemp result.
func copyLocal(url string) (string, error) {
	path, err := localFile(url)
	if err != nil {
		return "", err
	}
	src, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer src.Close()

	tmp, err := os.CreateTemp("", "paq-download-*")
	if err != nil {
		return "", fmt.Errorf("create temp file: %w", err)
	}
	_, err = io.Copy(tmp, src)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp.Name())
		return "", fmt.Errorf("copy %s: %w", path, err)
	}
	return tmp.Name(), nil
}

// localSHA256 hashes the file a file:// URL names.
func localSHA256(url string) (string, error) {
	path, err := localFile(url)
	if err != nil {
		return "", err
	}
	return filesha256(path)
}

// localChanged reports whether the file spec installs from differs from the
// one recorded with the hash installed. A source that cannot be read (e.g.
// after a clean of the build directory) keeps the installed copy, with a warning.
func localChanged(spec config.Spec, vars template.Vars, installed string, warn func(string)) bool {
	url, err := template.Resolve(spec.Source, vars)
	var sum string
	if err == nil {
		sum, err = localSHA256(url)
	}
	if err != nil {
		warn(fmt.Sprintf("cannot check the local source for changes, keeping the installed copy: %v", err))
		return false
	}
	return sum != installed
}
