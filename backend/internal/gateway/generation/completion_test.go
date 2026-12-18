package generation

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

func TestCompletion(t *testing.T) {
	require.True(t, RecordImmediateImages(capability.GenerateImage, "m", 1))
	require.False(t, RecordImmediateImages(capability.GenerateVideo, "m", 1))
	require.False(t, RecordImmediateImages(capability.VideoStatus, "m", 1))
	require.False(t, RecordImmediateImages(capability.GenerateImage, "m", 0))
}
