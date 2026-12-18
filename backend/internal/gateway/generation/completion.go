package generation

import (
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// completion.go distinguishes generated output from deferred video settlement.

// RecordImmediateImages requires an observed image and a priceable model.
// Video submission retains its evidence for task completion instead.
func RecordImmediateImages(operation capability.Operation, requestModel string, imageCount int) bool {
	return operation.IsImage() && imageCount > 0 && strings.TrimSpace(requestModel) != ""
}

// RewriteMappedMediaBody delegates model rewriting when mapped is true and
// model is nonblank. Otherwise returned body storage and content type remain shared with the
// input.
func RewriteMappedMediaBody(body []byte, contentType string, mapped bool, model string) ([]byte, string, error) {
	if !mapped || strings.TrimSpace(model) == "" {
		return body, contentType, nil
	}
	// A usable group mapping selects codec rewriting, which can change both
	// payload encoding and Content-Type; retain the codec's error for the
	// request adapter.
	return upstream.RewriteImageModel(body, contentType, model)
}
