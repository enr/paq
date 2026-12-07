package jsonpath

import (
	"encoding/json"
	"testing"
)

// FuzzSelect walks arbitrary JSON documents (API responses, so untrusted)
// with arbitrary selectors: Select must never panic, and an empty selector is
// always an error.
func FuzzSelect(f *testing.F) {
	for _, s := range [][2]string{{`{"a":{"b":1}}`, "a.b"}, {`{"assets":[{"digest":"x"}]}`, "assets.0.digest"}, {`[1,2]`, "-1"}, {`[1]`, "99999999999999999999"}, {`{}`, ""}, {`null`, "a"}} {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, doc, selector string) {
		var v any
		if json.Unmarshal([]byte(doc), &v) != nil {
			return
		}
		if _, err := Select(v, selector); selector == "" && err == nil {
			t.Fatal("Select with an empty selector succeeded, want an error")
		}
	})
}
