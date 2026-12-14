package modelcatalog

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// Attribute copies are used by requests that change reasoning, localization,
// and media data independently. Mutating the fixture's populated nested
// representations in one copy checks that its source values, including nil and
// empty lists, retain their serialized content.

// TestAttributesCloneOwnsNestedValues mutates localization, reasoning,
// conditions, Responses, and media values returned by Clone. The source JSON
// must remain unchanged, with empty image sizes distinct from missing output formats.
func TestAttributesCloneOwnsNestedValues(t *testing.T) {
	var source Attributes
	require.NoError(t, json.Unmarshal([]byte(`{"display_name":"sample","display_name_localization":{"source":"sample","source_locale":"en","translations":{"zh":{"value":"示例","source_revision":1}},"reviewed_locales":["zh"]},"input_modalities":["text"],"reasoning_options":[{"type":"effort","values":[null,"high"]},{"type":"budget_tokens","min":1,"max":100}],"conditions":{"temperature":{"thinking":false,"efforts":["none"]}},"responses":{"persistent_reasoning":true,"hosted_clock":false},"media":{"image_sizes":[],"complexities":[],"max_reference_images":3,"input_fidelity":false}}`), &source))
	before, err := json.Marshal(source)
	require.NoError(t, err)
	clone := source.Clone()
	*clone.DisplayName = "other"
	*clone.DisplayNameLocalization.SourceLocale = "zh"
	delete(clone.DisplayNameLocalization.Translations, "zh")
	clone.DisplayNameLocalization.ReviewedLocales[0] = "en"
	(*clone.InputModalities)[0] = "image"
	*(*clone.ReasoningOptions)[0].Values[1] = "low"
	*(*clone.ReasoningOptions)[1].Max = 2
	condition := (*clone.Conditions)["temperature"]
	*condition.Thinking = true
	condition.Efforts[0] = "high"
	*clone.Responses.PersistentReasoning = false
	*clone.Responses.HostedClock = true
	clone.Responses.VideoRead = valuePointer(true)
	*clone.Media.MaxReferenceImages = 9
	*clone.Media.InputFidelity = true
	clone.Media.ImageSizes = append(clone.Media.ImageSizes, "4K")
	clone.Media.Complexities = append(clone.Media.Complexities, "low")
	after, err := json.Marshal(source)
	require.NoError(t, err)
	require.JSONEq(t, string(before), string(after))
	require.NotNil(t, source.Media.ImageSizes)
	require.NotNil(t, source.Media.Complexities)
	require.Nil(t, source.Media.OutputFormats)
}
