package search

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// TestAlphaSearchLimits checks boundary accounting independently for each
// native section. Neither query text nor location values may leak into losses.
func TestAlphaSearchLimits(t *testing.T) {
	input := []byte(`{"settings":{"search_context_size":"medium","user_location":{"id":9007199254740993}},"commands":"` + strings.Repeat("a", 11999) + `","input":"` + strings.Repeat("b", 7998) + `"}`)
	req, losses, err := DecodeAlpha(input, "model")
	require.NoError(t, err)
	require.Equal(t, "medium", req.ContextSize)
	require.JSONEq(t, `{"id":9007199254740993}`, string(req.Location))
	require.Equal(t, 1, strings.Count(req.Query, "...<truncated>"))
	require.Equal(t, []ir.Loss{{Kind: ir.LossSearchInputTruncated, Path: "commands"}}, losses)
}

func FuzzDecodeAlpha(f *testing.F) {
	f.Add([]byte(`{"commands":{"search_query":[{"q":"news"}]}}`))
	f.Add([]byte(`{"input":null,"settings":{"user_location":[]}}`))
	f.Fuzz(func(t *testing.T, body []byte) {
		req, losses, err := DecodeAlpha(body, "m")
		if err != nil {
			return
		}
		if len(req.Query) > 25000 || len(losses) > 3 {
			t.Fatal("search input bounds exceeded")
		}
	})
}
