package openai

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestCopyOpenAIUsageFromResponsesUsageTrustsCanonicalCacheCreationValue
// supplies a zero canonical cache-write count beside nonzero nested detail.
// Copying must retain that canonical zero and the supplied input/cache-read
// counts, including the nested cached-token observation.
func TestCopyOpenAIUsageFromResponsesUsageTrustsCanonicalCacheCreationValue(t *testing.T) {
	usage := &ResponsesUsage{
		InputTokens:              20,
		OutputTokens:             2,
		CacheCreationInputTokens: 0,
		InputTokensDetails: &ResponsesInputTokensDetails{
			CachedTokens:     3,
			CacheWriteTokens: 19,
		},
	}

	got := CopyForwardUsage(usage)

	require.Equal(t, 20, got.InputTokens)
	require.Equal(t, 3, got.CacheReadInputTokens)
	require.Zero(t, got.CacheCreationInputTokens)
}

// TestImageOutputTokenDetails uses the Image API's optional output-details shape.
// Missing details price all reported output as image tokens, while explicit zero
// remains zero and ordinary Responses extraction never performs that inference.
func TestImageOutputTokenDetails(t *testing.T) {
	body := []byte(`{"usage":{"input_tokens":5,"output_tokens":100}}`)
	var usage ForwardUsage
	ok, err := MergeImageResponseUsage(&usage, body)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, 100, usage.ImageOutputTokens)
	ordinary, _ := ExtractOpenAIUsageFromJSONBytes(body)
	require.Zero(t, ordinary.ImageOutputTokens)
	ok, err = MergeImageResponseUsage(&usage, []byte(`{"usage":{"output_tokens":100,"output_tokens_details":{"image_tokens":0,"text_tokens":100}}}`))
	require.NoError(t, err)
	require.True(t, ok)
	require.Zero(t, usage.ImageOutputTokens)
}

// TestMergeImageResponseUsage separates absent observations from zero tokens
// and keeps image and cache details when a sparse tail adds output tokens.
func TestMergeImageResponseUsage(t *testing.T) {
	var usage ForwardUsage
	observe := func(raw []byte) bool {
		t.Helper()
		ok, err := MergeImageResponseUsage(&usage, raw)
		require.NoError(t, err)
		return ok
	}
	require.False(t, observe([]byte(`{"type":"image_generation.completed"}`)))
	require.True(t, observe([]byte(`{"usage":{"input_tokens":0,"output_tokens":0}}`)))
	require.Zero(t, usage)
	require.True(t, observe([]byte(`{"usage":{"input_tokens":50,"input_tokens_details":{"cached_tokens":10,"cached_tokens_details":{"image_tokens":5},"cache_write_tokens":3,"image_tokens":17}}}`)))
	require.True(t, observe([]byte(`{"usage":{"output_tokens":23}}`)))
	got := usage.ImageTokenUsage()
	require.Equal(t, 50, got.InputTokens)
	require.Equal(t, 10, got.CacheReadInputTokens)
	require.Equal(t, 3, got.CacheCreationInputTokens)
	require.Equal(t, 5, got.ImageCacheReadTokens)
	require.Equal(t, 17, got.ImageInputTokens)
	require.Equal(t, 23, got.ImageOutputTokens)
}
