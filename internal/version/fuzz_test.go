package version

import "testing"

// FuzzCompare checks that Compare is a consistent ordering on arbitrary
// version strings: reflexive and antisymmetric, so "is the remote newer" and
// "is the local older" never disagree.
func FuzzCompare(f *testing.F) {
	for _, s := range [][2]string{{"1.2.3", "1.2.4"}, {"1.10.0", "1.9.0"}, {"21.0.12.1", "21.0.12"}, {"1.x.3", "1.0.3"}, {"", "0"}, {"v1", "1"}} {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		if got := Compare(a, a); got != 0 {
			t.Fatalf("Compare(%q, %q) = %d, want 0", a, a, got)
		}
		if ab, ba := sign(Compare(a, b)), sign(Compare(b, a)); ab != -ba {
			t.Fatalf("Compare(%q, %q) sign %d, Compare(%q, %q) sign %d: not antisymmetric", a, b, ab, b, a, ba)
		}
	})
}
