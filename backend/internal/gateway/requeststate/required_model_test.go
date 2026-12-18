package requeststate

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRequiredModel(t *testing.T) {
	raw, ok := RequiredModel([]byte(`{"model":" my-model "}`), false)
	require.True(t, ok)
	require.Equal(t, " my-model ", raw)
	trimmed, ok := RequiredModel([]byte(`{"model":" my-model "}`), true)
	require.True(t, ok)
	require.Equal(t, "my-model", trimmed)
}
