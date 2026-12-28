package manifest

import (
	"encoding/json"
	"fmt"
	"math/big"
)

// totals.go enforces integer sums before installation, migration or an edit
// can persist a configuration. There is no expression evaluator or plugin RPC.

// ConfigTotal adds fields, optionally multiplying each by a parallel weight
// field. Every input must have an integer default, even for disabled plugins.
type ConfigTotal struct {
	Fields  []string      `json:"fields"`
	Weights []string      `json:"weights,omitempty"`
	Target  int64         `json:"target"`
	AtMost  bool          `json:"atMost,omitempty"`
	Message LocalizedText `json:"message"`
}

func (c Config) validateTotals(e *ValidationError) {
	defaults := make(map[string]any)
	for _, field := range c.Fields {
		if field.Type == "integer" && len(field.Default) != 0 {
			defaults[field.Key], _ = decodeValue(field.Default)
		}
	}
	// Bound work across all constraints, including repeated field references.
	remaining := 4 * maxConfigFields
	for i, total := range c.Totals {
		path := fmt.Sprintf("config.totals[%d]", i)
		remaining -= len(total.Fields) + len(total.Weights)
		if remaining < 0 || len(total.Fields) == 0 || len(total.Weights) > 0 && len(total.Fields) != len(total.Weights) {
			e.add(path, "must have fields, matching optional weights and at most 4096 references in total")
			return
		}
		validateText(e, path+".message", total.Message, 160)
		if total.Target < -(1<<53-1) || total.Target > 1<<53-1 || !total.matches(defaults) {
			e.add(path, "requires an exact target and defaulted integer fields satisfying the total")
		}
	}
}

// matches uses the normalized numeric spelling so exponent notation, large
// products and cancelling terms have the same meaning on every platform.
func (t ConfigTotal) matches(values map[string]any) bool {
	integer := func(key string) *big.Int {
		number, ok := values[key].(json.Number)
		if !ok {
			return nil
		}
		n, ok := new(big.Rat).SetString(number.String())
		if !ok || !n.IsInt() {
			return nil
		}
		return n.Num()
	}
	sum := new(big.Int)
	for i, key := range t.Fields {
		term := integer(key)
		if term == nil {
			return false
		}
		if len(t.Weights) > 0 {
			weight := integer(t.Weights[i])
			if weight == nil {
				return false
			}
			term.Mul(term, weight)
		}
		sum.Add(sum, term)
	}
	cmp := sum.Cmp(big.NewInt(t.Target))
	return cmp == 0 || t.AtMost && cmp < 0
}
