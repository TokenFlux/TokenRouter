package routing

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// A group-model error needs stable public text for empty, effort-gated,
// effort-fallback, and large suggestion lists. These cases check nil
// receivers, trimming of the requested identity, canonical effort ordering,
// exclusion of the requested effort from SupportedEfforts, and a twenty-name
// list followed by an omitted count while retaining the original source slices.

// TestGroupModelUnsupportedErrorPresentation formats nil errors,
// whitespace-padded requests, effort-gated errors, effort-only fallback models,
// and twenty-one suggestions. Text must use the expected trimmed identity,
// canonical effort ordering, and omitted count while the source slices retain
// their original contents.
func TestGroupModelUnsupportedErrorPresentation(t *testing.T) {
	t.Run("nil", func(t *testing.T) {
		var err *GroupModelUnsupportedError
		require.Empty(t, err.Error())
	})
	t.Run("empty models", func(t *testing.T) {
		err := &GroupModelUnsupportedError{RequestedModel: "  requested  "}
		require.Equal(t, `The current group does not support the requested model "requested"`, err.Error())
	})
	t.Run("effort missing", func(t *testing.T) {
		efforts := []string{"xhigh", "low", "high", "low", "invalid"}
		err := &GroupModelUnsupportedError{
			RequestedModel:   "gemini-4-hydrogen",
			SupportedEfforts: efforts,
		}
		require.Equal(
			t,
			`The current group does not support the requested model "gemini-4-hydrogen" without a supported reasoning effort. Supported reasoning efforts: low, high, xhigh`,
			err.Error(),
		)
		require.Equal(t, []string{"xhigh", "low", "high", "low", "invalid"}, efforts)
	})
	t.Run("effort mismatch with available models", func(t *testing.T) {
		err := &GroupModelUnsupportedError{
			RequestedModel:   "gemini-4-carbon",
			RequestedEffort:  "EXTRA_HIGH",
			SupportedEfforts: []string{"high", "low", "medium", "xhigh"},
			AvailableModels:  []string{"gemini-4-hydrogen", "gemini-4-neon"},
		}
		require.Equal(
			t,
			`The current group does not support the requested model "gemini-4-carbon" with reasoning effort "xhigh". Supported reasoning efforts: low, medium, high. Available models: gemini-4-hydrogen, gemini-4-neon`,
			err.Error(),
		)
	})
	t.Run("requested effort excluded leaving no effort clause", func(t *testing.T) {
		err := &GroupModelUnsupportedError{
			RequestedModel:   "gemini-4-hydrogen",
			RequestedEffort:  "high",
			SupportedEfforts: []string{"high"},
		}
		require.Equal(
			t,
			`The current group does not support the requested model "gemini-4-hydrogen"`,
			err.Error(),
		)
	})
	t.Run("effort-only fallback suggestions when direct models are empty", func(t *testing.T) {
		err := &GroupModelUnsupportedError{
			RequestedModel:            "gemini-4-hydrogn",
			AvailableModelsWithEffort: []string{"gemini-4-carbon", "gemini-4-hydrogen", "gemini-4-neon"},
		}
		require.Equal(
			t,
			`The current group does not support the requested model "gemini-4-hydrogn". Available models (require reasoning effort): gemini-4-carbon, gemini-4-hydrogen, gemini-4-neon`,
			err.Error(),
		)
	})
	t.Run("bounded list does not mutate source", func(t *testing.T) {
		models := make([]string, 21)
		for i := range models {
			models[i] = fmt.Sprintf("model-%02d", i)
		}
		err := &GroupModelUnsupportedError{RequestedModel: "requested", AvailableModels: models}
		want := `The current group does not support the requested model "requested". Available models: ` + strings.Join(models[:20], ", ") + ", and 1 more"
		require.Equal(t, want, err.Error())
		require.Len(t, models, 21)
		require.Equal(t, "model-20", models[20])
	})
}
