package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/enr/paq/embedded"
	"github.com/enr/paq/internal/config"
	"github.com/enr/paq/internal/ui"
)

func TestEmbeddedRecipesAreDescribed(t *testing.T) {
	specs, err := config.LoadEmbeddedRegistry(embedded.RegistryFS)
	if err != nil {
		t.Fatal(err)
	}
	for name, spec := range specs {
		if spec.Description == "" || len(spec.Description) > 60 {
			t.Errorf("%s: description %q must be 1-60 characters", name, spec.Description)
		}
		if !spec.IsMeta() && !strings.HasPrefix(spec.Homepage, "https://") {
			t.Errorf("%s: homepage %q is not an https URL", name, spec.Homepage)
		}
	}
}

func TestSearchMatchesDescriptionWords(t *testing.T) {
	doctorEnv(t, "")
	search := func(query string) map[string]ui.RegistryEntry {
		out := withJSON(t, func() {
			if _, err := listDefinitions(query); err != nil {
				t.Fatal(err)
			}
		})
		var rows []ui.RegistryEntry
		if err := json.Unmarshal([]byte(out), &rows); err != nil {
			t.Fatal(err)
		}
		found := map[string]ui.RegistryEntry{}
		for _, r := range rows {
			found[r.Name] = r
		}
		return found
	}
	if got := search("JSON"); got["jq"].Description == "" || got["jq"].Homepage == "" || len(got) == 0 {
		t.Errorf("search JSON = %+v, want jq with its description", got)
	}
	if got := search("text editor"); len(got) != 2 {
		t.Errorf("search \"text editor\" = %+v, want fresh and micro", got)
	}
	// Not a substring match on the description ("forge" matches by name).
	if got := search("rg"); len(got) != 2 || got["ripgrep"].Name == "" || got["forge"].Name == "" {
		t.Errorf("search rg = %+v, want only ripgrep and forge", got)
	}
}
