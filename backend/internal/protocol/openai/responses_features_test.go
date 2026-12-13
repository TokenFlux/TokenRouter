package openai

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestPersistentFeatureSources covers native settings, client clock tools
// and transitions. A prompt or a disabled effort by itself must never select
// persistent reasoning for an unrelated client.
func TestPersistentFeatureSources(t *testing.T) {
	for _, tc := range []struct {
		name   string // source under test
		body   string // original wire object
		codex  bool   // trusted client recognition
		active bool   // effective persistent selection
	}{
		{"ordinary", `{"reasoning":{"effort":"disabled"},"input":"clock persistent"}`, false, false},
		{"codex", `{"reasoning":{"effort":"disabled"}}`, true, true},
		{"namespace", `{"reasoning":{"effort":"disabled"},"tools":[{"type":"namespace","name":"clock","tools":[{"type":"function","name":"curr_time"}]}]}`, false, true},
		{"lite", `{"reasoning":{"effort":"disabled"},"input":[{"type":"additional_tools","tools":[{"type":"namespace","name":"clock","tools":[{"type":"function","name":"sleep"}]}]}]}`, false, true},
		{"native", `{"reasoning":{"experimental":{"persistent":{"deadline":"24h"}}},"tools":[{"type":"clock"}]}`, false, true},
		{"renew", `{"input":[{"type":"configuration_update","reasoning":{"experimental":{"persistent":{"deadline":"24h"}}}}],"tools":[{"type":"clock"}]}`, false, true},
		{"exit", `{"reasoning":{"effort":"disabled"},"input":[{"type":"configuration_update","reasoning":{"effort":"low"}}]}`, true, false},
		{"text", `{"input":[{"role":"user","content":"<persistent_mode>Finish by 1 UTC</persistent_mode>"}]}`, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			features, err := InspectResponses([]byte(tc.body), tc.codex)
			require.NoError(t, err)
			require.Equal(t, tc.active, features.Persistent)
		})
	}
}

// TestResponsesFeatureErrors rejects unsupported hosted resources before
// scheduling. Existing document and image references remain outside the new
// file restrictions and continue to their ordinary provider checks.
func TestResponsesFeatureErrors(t *testing.T) {
	for _, body := range []string{
		`{"reasoning":{"experimental":{"persistent":{"deadline":"1h"}}},"tools":[{"type":"clock"}]}`,
		`{"reasoning":{"experimental":{"persistent":{"deadline":"24h"}}}}`,
		`{"reasoning":{"experimental":{"persistent":{"deadline":"24h"}},"effort":"high"},"tools":[{"type":"clock"}]}`,
		`{"tools":[{"type":"video_read","execution":"server"}]}`,
		`{"input":[{"content":[{"type":"input_video_reference","execution":"client","video_id":"demo"}]}]}`,
		`{"tools":[{"type":"video_read","execution":"client"}],"input":[{"content":[{"type":"input_video_reference","execution":"client","file_id":"file-test"}]}]}`,
		`{"background":true,"tools":[{"type":"video_read","execution":"client"}]}`,
		`{"input":[{"content":[{"type":"input_audio","audio_url":"https://example.org/clip.wav"}]}]}`,
		`{"input":[{"content":[{"type":"input_audio","file_id":"file-a","audio_url":"data:audio/wav;base64,QQ=="}]}]}`,
		`{"input":[{"content":[{"type":"input_audio","input_audio":{"data":"AA=="},"audio_url":"data:audio/wav;base64,QQ=="}]}]}`,
		`{"input":[{"content":[{"type":"input_audio","audio_url":"data:audio/pcm;base64,AAA=","format":{"type":"audio/pcm","sample_rate":7999}}]}]}`,
	} {
		_, err := InspectResponses([]byte(body), false)
		require.Error(t, err, body)
	}
	features, err := InspectResponses([]byte(`{"input":[{"content":[{"type":"input_image","file_id":"file-a"},{"type":"input_file","file_id":"file-b"}]}]}`), false)
	require.NoError(t, err)
	require.False(t, features.Native())
}

// TestAudioFormats checks each compressed MIME type and the data URL size
// boundary. A declared media type alone does not guarantee usable duration
// metadata, so compressed placeholders must use the bounded estimate.
func TestAudioFormats(t *testing.T) {
	for _, mime := range []string{"wav", "mpeg", "mp4", "webm", "ogg"} {
		clip, err := DecodeAudioPart([]byte(`{"type":"input_audio","audio_url":"data:audio/` + mime + `;base64,AAAA"}`))
		require.NoError(t, err)
		count, reason := clip.Tokens(ContextAudioRate)
		require.Equal(t, InlineMediaTokens, count)
		require.NotEmpty(t, reason)
	}
	if testing.Short() {
		return
	}
	// A single oversized data URL must fail before any container parsing is
	// attempted. The prefix itself contributes to the upstream size limit.
	data := strings.Repeat("A", MaxAudioURLBytes)
	_, err := DecodeAudioPart([]byte(`{"audio_url":"data:audio/wav;base64,` + data + `"}`))
	require.ErrorContains(t, err, "50 MiB")
}

// TestResponsesInputPrecedence covers the OAuth array alias and public prompt
// templates. Non-null input, including an empty list, must always take precedence
// over fields that will be discarded before dispatch.
func TestResponsesInputPrecedence(t *testing.T) {
	for _, body := range []string{
		`{"input":[],"prompt":[{"type":"configuration_update","reasoning":{"effort":"disabled"}}]}`,
		`{"prompt":{"id":"pmpt_template","variables":{"input_audio":{"file_id":"opaque"}}}}`,
	} {
		features, err := InspectResponses([]byte(body), true)
		require.NoError(t, err)
		require.False(t, features.Native())
	}
	features, err := InspectResponses([]byte(`{"prompt":[{"type":"configuration_update","reasoning":{"effort":"disabled"}}]}`), true)
	require.NoError(t, err)
	require.True(t, features.Persistent)
}
