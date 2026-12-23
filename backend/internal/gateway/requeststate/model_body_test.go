package requeststate

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	openaiprotocol "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
)

// TestOpenAIModelMappedBody maps one request to a different upstream model
// through the OpenAI byte rewriter. The callback runs once, and the returned
// body changes while the supplied client model remains intact.
func TestOpenAIModelMappedBody(t *testing.T) {
	body := []byte(`{"model":"alias","input":"hello"}`)
	calls := 0

	forwardBody := ModelMappedBody(body, true, "gpt-5.4", func(body []byte, newModel string) []byte {
		calls++
		return openaiprotocol.ReplaceModelInBody(body, newModel)
	})

	require.Equal(t, 1, calls)
	require.Equal(t, "gpt-5.4", gjson.GetBytes(forwardBody, "model").String())
	require.Equal(t, "alias", gjson.GetBytes(body, "model").String())
}

// TestUnchangedModelBody keeps the original bytes when no rewrite applies.
func TestUnchangedModelBody(t *testing.T) {
	body := []byte(`{"model":"alias","input":"hello"}`)
	unmapped := ModelMappedBody(body, false, "ignored", func([]byte, string) []byte {
		t.Fatal("an unmapped request must not invoke the replacer")
		return nil
	})
	require.Same(t, &body[0], &unmapped[0])
	noReplacer := ModelMappedBody(body, true, "ignored", nil)
	require.Same(t, &body[0], &noReplacer[0])
}
