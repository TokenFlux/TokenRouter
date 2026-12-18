package generation

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/routing"
)

func TestCompletion(t *testing.T) {
	require.True(t, RecordImmediateImages(routing.GenerateImage, "m", 1))
	require.False(t, RecordImmediateImages(routing.GenerateVideo, "m", 1))
	require.False(t, RecordImmediateImages(routing.VideoStatus, "m", 1))
	require.False(t, RecordImmediateImages(routing.GenerateImage, "m", 0))
}
