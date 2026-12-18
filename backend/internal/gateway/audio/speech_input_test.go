package audio

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSpeechInput(t *testing.T) {
	require.Equal(t, "", TTSInputText([]byte(`{"input":"  ","text":"fallback"}`)))
	require.Equal(t, "fallback", TTSInputText([]byte(`{"input":null,"text":" fallback "}`)))
	require.Equal(t, "last", TTSInputText([]byte(`{"input":3,"prompt":"last"}`)))
}
