package question

import (
	"encoding/json"
	"slices"
	"testing"
)

// The options column always gets a JSON list: [] when there are none, never
// JSON null.
func TestOptionsJSON(t *testing.T) {
	for _, tt := range []struct {
		in   []string
		want string
	}{
		{nil, "[]"},
		{[]string{}, "[]"},
		{[]string{"Mitosis", "Osmosis"}, `["Mitosis","Osmosis"]`},
	} {
		if got := string(optionsJSON(tt.in)); got != tt.want {
			t.Errorf("optionsJSON(%#v) = %s, want %s", tt.in, got, tt.want)
		}
	}
}

// What the column holds goes out as a list of strings: anything else, which
// only a row made by hand could hold, as [], never null.
func TestOptionsOf(t *testing.T) {
	for _, tt := range []struct {
		raw  string
		want []string
	}{
		{`["a","b"]`, []string{"a", "b"}},
		{`[]`, []string{}},
		{`null`, []string{}},
		{`{"a":1}`, []string{}},
		{`[1, 2]`, []string{}},
		{``, []string{}},
	} {
		if got := OptionsOf(json.RawMessage(tt.raw)); got == nil || !slices.Equal(got, tt.want) {
			t.Errorf("OptionsOf(%s) = %#v, want %#v", tt.raw, got, tt.want)
		}
	}
}
