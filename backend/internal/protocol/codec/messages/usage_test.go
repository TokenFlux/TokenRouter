package messages

import (
	"encoding/json/jsontext"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestMessagesUsageDisjointBucketsTTLAndCompatibleAliases verifies disjoint
// Anthropic prompt buckets, 5m/1h cache_creation TTL pointers, speed preservation,
// and compatible prompt_tokens or cache hit/miss alias normalization. Re-encoding
// disjoint IR buckets must keep input_tokens separate from cache reads and writes.
func TestMessagesUsageDisjointBucketsTTLAndCompatibleAliases(t *testing.T) {
	env := []byte(`{"usage":{"input_tokens":120,"cache_read_input_tokens":640,"cache_creation_input_tokens":300,"cache_creation":{"ephemeral_5m_input_tokens":180,"ephemeral_1h_input_tokens":120},"output_tokens":28,"speed":"fast"}}`)
	var holder struct {
		Usage jsontext.Value `json:"usage"`
	}
	require.NoError(t, unmarshalJSONObject(env, &holder))

	u, err := decodeMessagesUsage(env, holder.Usage)
	require.NoError(t, err)
	require.NotNil(t, u)
	require.Equal(t, int64(120), u.Input)
	require.Equal(t, int64(640), u.CacheRead)
	require.Equal(t, int64(300), u.CacheWrite)
	require.NotNil(t, u.CacheWrite5m)
	require.Equal(t, int64(180), *u.CacheWrite5m)
	require.NotNil(t, u.CacheWrite1h)
	require.Equal(t, int64(120), *u.CacheWrite1h)
	require.Equal(t, int64(28), u.Output)
	require.Equal(t, "fast", u.Speed)

	wireOut := encodeMessagesUsage(u)
	require.Equal(t, int64(120), wireOut.InputTokens)
	require.Equal(t, int64(640), wireOut.CacheReadInputTokens)
	require.Equal(t, int64(300), wireOut.CacheCreationInputTokens)
	require.Equal(t, int64(28), wireOut.OutputTokens)
	require.Equal(t, "fast", wireOut.Speed)
	require.NotNil(t, wireOut.CacheCreation)
	require.Equal(t, int64(180), *wireOut.CacheCreation.Ephemeral5mInputTokens)
	require.Equal(t, int64(120), *wireOut.CacheCreation.Ephemeral1hInputTokens)

	// Compatible inclusive prompt_tokens + prompt_tokens_details.cached_tokens.
	compatEnv := []byte(`{"usage":{"prompt_tokens":500,"output_tokens":15,"prompt_tokens_details":{"cached_tokens":200}}}`)
	require.NoError(t, unmarshalJSONObject(compatEnv, &holder))
	compatUsage, err := decodeMessagesUsage(compatEnv, holder.Usage)
	require.NoError(t, err)
	require.Equal(t, int64(300), compatUsage.Input)
	require.Equal(t, int64(200), compatUsage.CacheRead)
	require.Equal(t, int64(15), compatUsage.Output)

	// Compatible DeepSeek-style prompt_cache_hit_tokens + prompt_cache_miss_tokens.
	dsEnv := []byte(`{"usage":{"prompt_cache_hit_tokens":150,"prompt_cache_miss_tokens":50,"output_tokens":12}}`)
	require.NoError(t, unmarshalJSONObject(dsEnv, &holder))
	dsUsage, err := decodeMessagesUsage(dsEnv, holder.Usage)
	require.NoError(t, err)
	require.Equal(t, int64(50), dsUsage.Input)
	require.Equal(t, int64(150), dsUsage.CacheRead)
	require.Equal(t, int64(12), dsUsage.Output)
}

// TestMessagesUsageWireJSONGuardNegativeCountersAndSparseDelta verifies that
// duplicate or case-ambiguous usage keys and negative token counters fail decoding.
// Sparse message_delta updates must retain prior prompt, cache, TTL, and speed
// observations while honoring explicit zero output_tokens overrides.
func TestMessagesUsageWireJSONGuardNegativeCountersAndSparseDelta(t *testing.T) {
	badEnvelope := []byte(`{"USAGE":{"input_tokens":10,"output_tokens":5}}`)
	_, err := decodeMessagesUsage(badEnvelope, jsontext.Value(`{"input_tokens":10,"output_tokens":5}`))
	require.Error(t, err)

	badCase := []byte(`{"usage":{"Input_Tokens":10,"output_tokens":5}}`)
	_, err = decodeMessagesUsage(badCase, jsontext.Value(`{"Input_Tokens":10,"output_tokens":5}`))
	require.Error(t, err)

	dupKey := []byte(`{"usage":{"input_tokens":10,"output_tokens":5,"output_tokens":9}}`)
	_, err = decodeMessagesUsage(dupKey, jsontext.Value(`{"input_tokens":10,"output_tokens":5,"output_tokens":9}`))
	require.Error(t, err)

	dupNestedTTL := []byte(`{"usage":{"input_tokens":10,"output_tokens":5,"cache_creation":{"ephemeral_5m_input_tokens":4,"ephemeral_5m_input_tokens":8}}}`)
	_, err = decodeMessagesUsage(dupNestedTTL, jsontext.Value(`{"input_tokens":10,"output_tokens":5,"cache_creation":{"ephemeral_5m_input_tokens":4,"ephemeral_5m_input_tokens":8}}`))
	require.Error(t, err)

	negInput := []byte(`{"usage":{"input_tokens":-1,"output_tokens":5}}`)
	_, err = decodeMessagesUsage(negInput, jsontext.Value(`{"input_tokens":-1,"output_tokens":5}`))
	require.Error(t, err)

	negTTL := []byte(`{"usage":{"input_tokens":1,"output_tokens":5,"cache_creation":{"ephemeral_5m_input_tokens":-5}}}`)
	_, err = decodeMessagesUsage(negTTL, jsontext.Value(`{"input_tokens":1,"output_tokens":5,"cache_creation":{"ephemeral_5m_input_tokens":-5}}`))
	require.Error(t, err)

	var tracker streamUsageTracker
	startFrame := []byte(`{"type":"message_start","message":{"usage":{"input_tokens":100,"cache_read_input_tokens":40,"cache_creation_input_tokens":60,"cache_creation":{"ephemeral_5m_input_tokens":60},"output_tokens":3,"speed":"fast"}}}`)
	startRaw := jsontext.Value(`{"input_tokens":100,"cache_read_input_tokens":40,"cache_creation_input_tokens":60,"cache_creation":{"ephemeral_5m_input_tokens":60},"output_tokens":3,"speed":"fast"}`)
	u1, ok, err := tracker.observe(startFrame, startRaw, true)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, int64(100), u1.Input)
	require.Equal(t, int64(40), u1.CacheRead)
	require.Equal(t, int64(60), u1.CacheWrite)
	require.Equal(t, int64(60), *u1.CacheWrite5m)
	require.Equal(t, int64(0), *u1.CacheWrite1h)
	require.Equal(t, int64(3), u1.Output)
	require.Equal(t, "fast", u1.Speed)

	// Explicit output_tokens:0 on message_delta overrides Output=3 to 0 while keeping prompt/cache/speed.
	deltaZeroOut := []byte(`{"type":"message_delta","usage":{"output_tokens":0}}`)
	u2, ok, err := tracker.observe(deltaZeroOut, jsontext.Value(`{"output_tokens":0}`), false)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, int64(100), u2.Input)
	require.Equal(t, int64(40), u2.CacheRead)
	require.Equal(t, int64(60), u2.CacheWrite)
	require.Equal(t, int64(0), u2.Output)
	require.Equal(t, "fast", u2.Speed)

	// Sparse 1h TTL update on message_delta updates 1h bucket while keeping 5m=60 and Input=100.
	delta1h := []byte(`{"type":"message_delta","usage":{"output_tokens":35,"cache_creation_input_tokens":80,"cache_creation":{"ephemeral_1h_input_tokens":20}}}`)
	u3, ok, err := tracker.observe(delta1h, jsontext.Value(`{"output_tokens":35,"cache_creation_input_tokens":80,"cache_creation":{"ephemeral_1h_input_tokens":20}}`), false)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, int64(100), u3.Input)
	require.Equal(t, int64(40), u3.CacheRead)
	require.Equal(t, int64(80), u3.CacheWrite)
	require.Equal(t, int64(60), *u3.CacheWrite5m)
	require.Equal(t, int64(20), *u3.CacheWrite1h)
	require.Equal(t, int64(35), u3.Output)
	require.Equal(t, "fast", u3.Speed)
}
