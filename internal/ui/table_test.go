package ui

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/enr/paq/internal/state"
)

func TestColWidths(t *testing.T) {
	cases := []struct {
		name    string
		headers []string
		rows    [][]string
		want    []int
	}{
		{
			name:    "header wider than all cells",
			headers: []string{"NAME", "VERSION"},
			rows:    [][]string{{"rg", "1.0"}},
			want:    []int{4, 7},
		},
		{
			name:    "cell wider than header",
			headers: []string{"NAME", "VERSION"},
			rows:    [][]string{{"a-very-long-tool-name", "1.0"}},
			want:    []int{21, 7},
		},
		{
			name:    "no rows",
			headers: []string{"NAME", "VERSION"},
			rows:    nil,
			want:    []int{4, 7},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := colWidths(tc.headers, tc.rows)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("colWidths(%v, %v) = %v, want %v", tc.headers, tc.rows, got, tc.want)
			}
		})
	}
}

func TestLsDestShowsTheExecutables(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "bin")
	one, two := filepath.Join(bin, "uv"), filepath.Join(bin, "uvx")
	for _, tc := range []struct {
		rec  state.InstalledApp
		want string
	}{
		{state.InstalledApp{Kind: "binaries", Dest: bin, Files: []string{one}}, one},
		{state.InstalledApp{Kind: "binaries", Dest: bin, Files: []string{one, two}}, filepath.Join(bin, "{uv,uvx}")},
		{state.InstalledApp{Kind: "file", Dest: one}, one},
		{state.InstalledApp{Kind: "dir", Dest: bin}, bin},
	} {
		if got := lsDest(tc.rec); got != tc.want {
			t.Errorf("lsDest(%+v) = %q, want %q", tc.rec, got, tc.want)
		}
	}
}
