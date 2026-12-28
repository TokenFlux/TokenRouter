package manifest

import (
	"encoding/json"
	"testing"
)

// totals_test.go checks the same constraints at pack and save time.
func TestConfigTotals(t *testing.T) {
	m := validManifest(t)
	label := LocalizedText{"en": "Check this total"}
	fields := []string{"a", "b"}
	for i, key := range []string{"a", "b", "x", "y"} {
		m.Config.Fields = append(m.Config.Fields, Field{Key: key, Type: "integer", Label: label, Default: json.RawMessage([]string{"25", "75", "4", "0"}[i])})
	}
	m.Config.Totals = []ConfigTotal{
		{Fields: fields, Target: 100, Message: label},
		{Fields: fields, Weights: []string{"x", "y"}, Target: 100, Message: label},
		{Fields: []string{"a"}, AtMost: true, Target: 50, Message: label},
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = parsed.Config.Normalize(map[string]any{"a": json.Number("5e1"), "b": 50, "x": 2}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []map[string]any{{"b": 74}, {"x": 5}, {"a": 100, "b": 0, "x": 1}, {"x": json.Number("1e25")}} {
		if result, err := parsed.Config.Normalize(bad); err == nil || result != nil {
			t.Fatal("accepted invalid total", bad)
		}
	}
	for _, total := range []ConfigTotal{
		{Fields: fields, Weights: []string{"x"}, Message: label},
		{Fields: []string{"reward"}, Message: label},
		{Fields: []string{"missing"}, Message: label},
		{Fields: fields, Target: 99, Message: label},
		{Fields: make([]string, 4097), Message: label},
		{Message: label},
	} {
		m.Config.Totals = []ConfigTotal{total}
		if m.Validate() == nil {
			t.Fatal("accepted invalid total schema")
		}
	}
}
