package apikey

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/routing/modelmap"
)

// TestNormalizeAPIKeyModelMapping supplies a padded exact rule alongside an
// unpadded wildcard rule. It checks the trimmed exact source and target while
// retaining the accepted wildcard source and its target.
func TestNormalizeAPIKeyModelMapping(t *testing.T) {
	normalized, err := NormalizeAPIKeyModelMapping(map[string]string{
		" codex-auto-review ": " gpt-5.6-luna ",
		"claude-*":            "claude-sonnet-4-6",
	})
	require.NoError(t, err)
	require.Equal(t, map[string]string{
		"codex-auto-review": "gpt-5.6-luna",
		"claude-*":          "claude-sonnet-4-6",
	}, normalized)
}

// TestNormalizeAPIKeyModelMappingRejectsInvalidRules supplies empty,
// self-targeting, oversized, duplicate, and malformed wildcard rules. It checks
// the invalid mapping error identity for each shape and for a rule count above
// the configured maximum.
func TestNormalizeAPIKeyModelMappingRejectsInvalidRules(t *testing.T) {
	tests := map[string]map[string]string{
		"空来源":     {" ": "target"},
		"空目标":     {"source": " "},
		"自身映射":    {"source": "source"},
		"来源大小写重复": {"source*-x": "target", "Source*-X": "other"},
		"来源多个通配":  {"source**": "target"},
		"目标通配":    {"source": "target*"},
		"去空格后重复":  {"source": "one", " source ": "two"},
		"来源过长":    {strings.Repeat("源", MaxAPIKeyModelNameRunes+1): "target"},
		"目标过长":    {"source": strings.Repeat("目", MaxAPIKeyModelNameRunes+1)},
	}
	for name, mapping := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := NormalizeAPIKeyModelMapping(mapping)
			require.Error(t, err)
			require.True(t, errors.Is(err, ErrInvalidAPIKeyModelMapping))
		})
	}

	tooMany := make(map[string]string, MaxAPIKeyModelMappingRules+1)
	for i := 0; i <= MaxAPIKeyModelMappingRules; i++ {
		tooMany[fmt.Sprintf("source-%d", i)] = fmt.Sprintf("target-%d", i)
	}
	_, err := NormalizeAPIKeyModelMapping(tooMany)
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrInvalidAPIKeyModelMapping))
}

// TestResolveAPIKeyModelMappingPriorityAndSinglePass combines exact,
// overlapping wildcard, chained-target, and differently cased source rules. It
// checks exact priority, longest-prefix selection, case-insensitive matching, and
// return of a target after one pass.
func TestResolveAPIKeyModelMappingPriorityAndSinglePass(t *testing.T) {
	mapping := map[string]string{
		"codex-*":           "wildcard-short",
		"codex-auto-*":      "wildcard-long",
		"codex-auto-review": "gpt-5.6-luna",
		"gpt-5.6-luna":      "must-not-chain",
		"CoDex-*-beta":      "case-folded",
	}

	model, matched := ResolveModelMapping(mapping, "codex-auto-review")
	require.True(t, matched)
	require.Equal(t, "gpt-5.6-luna", model)

	model, matched = ResolveModelMapping(mapping, "codex-auto-fix")
	require.True(t, matched)
	require.Equal(t, "wildcard-long", model)

	model, matched = ResolveModelMapping(mapping, "Codex-review-beta")
	require.True(t, matched)
	require.Equal(t, "case-folded", model)

	model, matched = ResolveModelMapping(mapping, "CODEX-review")
	require.True(t, matched)
	require.Equal(t, "wildcard-short", model)
}

// TestProjectModelNames supplies repeated models and unsorted aliases
// with available and absent targets plus a wildcard source. It checks model deduplication,
// retained model order, and lexical ordering of the eligible exact aliases.
func TestProjectModelNames(t *testing.T) {
	key := &APIKey{ModelMapping: map[string]string{
		"z-review": "gpt-5.6-luna",
		"a-review": "gpt-5.6-luna",
		"missing":  "not-requestable",
		"wild-*":   "gpt-5.6-luna",
	}}
	models, _ := key.ProjectModelNames([]string{"gpt-5.6-luna", "claude-sonnet-4-6", "gpt-5.6-luna"})
	require.Equal(t, []string{
		"gpt-5.6-luna",
		"claude-sonnet-4-6",
		"a-review",
		"z-review",
	}, models)
}

// TestMappingVectors shares boundary cases with the frontend and verifies
// that indexing cannot change which rule wins, even on legacy collisions.
func TestMappingVectors(t *testing.T) {
	data, err := os.ReadFile("../routing/modelmap/testdata/mapping.json")
	require.NoError(t, err)
	var cases []struct {
		Rules         map[string]string
		Model, Target string
		Conflict      bool
	}
	require.NoError(t, json.Unmarshal(data, &cases))
	require.NotEmpty(t, cases)
	for _, tc := range cases {
		want := modelmap.Result{Target: tc.Target, Matched: tc.Target != "", Conflict: tc.Conflict}
		if !want.Matched && !want.Conflict {
			want.Target = tc.Model
		}
		for range 20 {
			require.Equal(t, want, modelmap.Lookup(tc.Rules, tc.Model), tc.Model)
			keyResult := want
			if !keyResult.Matched && !keyResult.Conflict {
				keyResult.Target = strings.TrimSpace(tc.Model)
			}
			require.Equal(t, keyResult, (&APIKey{ModelMapping: tc.Rules}).LookupModelMapping(tc.Model), tc.Model)
			require.Equal(t, want, modelmap.Compile(tc.Rules).Lookup(tc.Model), tc.Model)
		}
	}
}

// TestAliasSpelling retains the existing public name and displays at most
// one alias for equivalent saved sources with identical destinations.
func TestAliasSpelling(t *testing.T) {
	key := &APIKey{ModelMapping: map[string]string{"LUNA": "base", "review": "base", "REVIEW": "base"}}
	names, _ := key.ProjectModelNames([]string{"Luna", "base"})
	require.Equal(t, []string{"Luna", "base", "REVIEW"}, names)
}
