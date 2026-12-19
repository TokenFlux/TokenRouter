package session

import (
	"encoding/json"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

// cyber_keys_test.go verifies internal transcript lookup-key derivation,
// continuation prefix matching, and the 256-entry newest-prefix cap.

// TestDeriveOpenAICyberTranscriptLookupKeys checks that continuation lookup
// keys contain an earlier model-generated prefix and retain at most 256 newest
// prefixes in oldest-to-newest order.
func TestDeriveOpenAICyberTranscriptLookupKeys(t *testing.T) {
	hit := []byte(`{"messages":[{"role":"user","content":"setup"},{"role":"assistant","content":"ready"},{"role":"user","content":"trigger"}]}`)
	continuation := []byte(`{"messages":[{"role":"user","content":"setup"},{"role":"assistant","content":"ready"},{"role":"user","content":"different trigger"},{"role":"assistant","content":"blocked"},{"role":"user","content":"continue"}]}`)
	hitKeys := CyberSessionTranscriptBlockKeys(77, hit)
	require.Len(t, hitKeys, 2)
	require.Contains(t, deriveOpenAICyberTranscriptBlockKeys(77, continuation).lookupKeys, hitKeys[1])

	messages := make([]map[string]string, 256+44)
	for i := range messages {
		messages[i] = map[string]string{"role": "user", "content": "message-" + strconv.Itoa(i)}
	}
	body, err := json.Marshal(map[string]any{"messages": messages})
	require.NoError(t, err)

	keys := deriveOpenAICyberTranscriptBlockKeys(77, body).lookupKeys
	require.Len(t, keys, 256)

	firstRetainedBody, err := json.Marshal(map[string]any{"messages": messages[:45]})
	require.NoError(t, err)
	firstRetainedPrefix := deriveOpenAICyberTranscriptBlockKeys(77, firstRetainedBody).lookupKeys
	require.Equal(t, firstRetainedPrefix[len(firstRetainedPrefix)-1], keys[0])

	fullKey := CyberSessionTranscriptBlockKeys(77, body)[0]
	require.Equal(t, fullKey, keys[len(keys)-1])
}
