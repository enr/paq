package verify

import (
	"os"
	"path/filepath"
	"testing"
)

// FuzzParseSHA256File feeds arbitrary checksum documents (downloaded, so
// untrusted) to the parser: it must never panic, and a hash it returns is
// always a well-formed lowercase sha256.
func FuzzParseSHA256File(f *testing.F) {
	h := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	for _, s := range []string{h, h + "  tool.zip\n", h + " *tool.zip\n", "SHA256 (tool.zip) = " + h + "\n", "# comment\n\n" + h + "  other\n", "MD5 (tool.zip) = abc\n", ""} {
		f.Add(s, "tool.zip")
	}
	f.Fuzz(func(t *testing.T, content, fileName string) {
		got, err := ParseSHA256File(writeChecksumFile(t, content), fileName)
		if err == nil && (len(got) != 64 || !isLowerHex(got)) {
			t.Fatalf("ParseSHA256File(%q, %q) = %q, want a lowercase 64-char hex hash", content, fileName, got)
		}
	})
}

// FuzzParseSHA512File is FuzzParseSHA256File for sha512 checksum documents.
func FuzzParseSHA512File(f *testing.F) {
	h := "cf83e1357eefb8bdf1542850d66d8007d620e4050b5715dc83f4a921d36ce9ce47d0d13c5d85f2b0ff8318d2877eec2f63b931bd47417a81a538327af927da3e"
	for _, s := range []string{h, h + "  tool.zip\n", "SHA512 (tool.zip) = " + h + "\n", ""} {
		f.Add(s, "tool.zip")
	}
	f.Fuzz(func(t *testing.T, content, fileName string) {
		got, err := ParseSHA512File(writeChecksumFile(t, content), fileName)
		if err == nil && (len(got) != 128 || !isLowerHex(got)) {
			t.Fatalf("ParseSHA512File(%q, %q) = %q, want a lowercase 128-char hex hash", content, fileName, got)
		}
	})
}

func writeChecksumFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "SUMS")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func isLowerHex(s string) bool {
	for _, r := range s {
		if !(r >= '0' && r <= '9') && !(r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}
