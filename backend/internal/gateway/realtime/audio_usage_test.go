package realtime

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAudioUsage(t *testing.T) {
	require.Nil(t, RealtimeAudioUsage(time.Minute, false))
	require.Nil(t, RealtimeAudioUsage(0, true))
	require.Equal(t, 1.5, RealtimeAudioUsage(90*time.Second, true).DurationOrUnits)
}
