package ir

import (
	"encoding/json/v2"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestEssenceDocJSONRoundTrip marshals and unmarshals an EssenceDoc covering
// request messages, tool declarations, reasoning tokens, and media hashes. It
// verifies deterministic serialization and omission of zero-valued optional
// fields.
func TestEssenceDocJSONRoundTrip(t *testing.T) {
	doc := EssenceDoc{
		System: []EssencePart{
			{Kind: PartText, Text: "System prompt", CacheTTL: "5m"},
		},
		Messages: []EssenceMessage{
			{
				Role: RoleUser,
				Parts: []EssencePart{
					{
						Kind: PartMedia,
						Media: &EssenceMedia{
							Type:        MediaImage,
							MIME:        "image/png",
							Source:      MediaSourceBase64,
							ContentHash: "abc123",
						},
					},
				},
			},
			{
				Role: RoleAssistant,
				Parts: []EssencePart{
					{
						Kind: PartReasoning,
						Reasoning: &EssenceReasoning{
							Segments: []string{"step 1"},
							Token: &EssenceToken{
								Scheme:     SchemeOpenAI,
								ProviderID: 42,
								Data:       "enc_xyz",
							},
						},
					},
					{
						Kind: PartToolCall,
						Call: &EssenceToolCall{
							CallID:    "call_9",
							Tool:      ToolRef{Kind: ToolFunction, Name: "lookup"},
							Arguments: `{"id":1}`,
						},
					},
				},
			},
		},
		Tools: []EssenceTool{
			{
				Kind:       ToolFunction,
				Name:       "lookup",
				SchemaHash: "deadbeef",
			},
		},
	}

	encoded, err := json.Marshal(doc, json.Deterministic(true))
	require.NoError(t, err)
	require.NotContains(t, string(encoded), `"finish"`)

	var decoded EssenceDoc
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	require.Equal(t, doc, decoded)
}
