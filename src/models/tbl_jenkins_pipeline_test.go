package models

import (
	"reflect"
	"testing"
)

func TestQueryLangs(t *testing.T) {
	for lang, want := range map[string][]string{
		"Vue":        {"Vue", "Vue/TS"},
		"TypeScript": {"TypeScript", "Vue/TS"},
		"Vue/TS":     {"Vue/TS"},
		"Java":       {"Java"},
	} {
		if got := QueryLangs(lang); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v, want %v", lang, got, want)
		}
	}
}
