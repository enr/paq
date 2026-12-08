package archive

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// FuzzSecurePath checks the zip-slip guard's contract on arbitrary entry
// names: whatever it accepts is relative and stays inside the root.
func FuzzSecurePath(f *testing.F) {
	for _, s := range []string{"a", "a/b", "./a", "..", "../x", "a/../../x", "/etc/passwd", `C:\x`, `\\host\share`, "..a", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		got, err := securePath(name)
		if err != nil {
			return
		}
		if filepath.IsAbs(got) || got == ".." || strings.HasPrefix(got, ".."+string(os.PathSeparator)) {
			t.Fatalf("securePath(%q) = %q, which escapes the extraction root", name, got)
		}
	})
}
