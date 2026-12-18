package app

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/config"
)

// TestRoutingDebugConfiguration supplies the process routing diagnostic switch.
// A missing configuration disables debugging and an explicit value controls it
// independently of any process environment left by an older deployment.
func TestRoutingDebugConfiguration(t *testing.T) {
	require.False(t, selectionOptions(nil).DebugRouting)
	cfg := &config.Config{Debug: config.DebugConfig{ModelRoutingLog: true}}
	require.True(t, selectionOptions(cfg).DebugRouting)
	cfg.Debug.ModelRoutingLog = false
	require.False(t, selectionOptions(cfg).DebugRouting)
}
