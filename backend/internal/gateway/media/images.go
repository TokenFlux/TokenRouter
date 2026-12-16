package media

import (
	"fmt"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	upstreamcore "github.com/TokenFlux/TokenRouter/internal/upstream"
)

// images.go attaches billing tiers to parsed image requests and retains
// completed generation evidence even on partial delivery failures.

// ImageUpload shares the multipart storage owned by the request.
type ImageUpload = upstreamcore.ImageUpload

// ImageRequest is the parsed native input, also used by the IR decoder.
type ImageRequest = upstreamcore.ImageRequest

// ParseImageRequest retains alias names until the provider model is known.
func ParseImageRequest(endpoint, contentType string, body []byte, validateModel bool) (*ImageRequest, error) {
	value, err := upstreamcore.ParseImageRequest(endpoint, contentType, body)
	if err != nil {
		return nil, err
	}
	value.SizeTier = NormalizeImageSizeTier(value.Size)
	if validateModel && value.Model != "" {
		if err := ValidateImageModel(value.Model); err != nil {
			return nil, err
		}
	}
	return value, nil
}

// ImageExecutionPath selects OAuth image handling for exact oauth or
// setup-token provider types, and API-key handling for exact apikey. Other
// spellings return an unsupported-provider error without trimming or case
// folding.
func ImageExecutionPath(providerType string) (bool, error) {
	switch providerType {
	case "apikey":
		return false, nil
	case "oauth", "setup-token":
		return true, nil
	default:
		return false, fmt.Errorf("unsupported provider type: %s", providerType)
	}
}

// ValidateImageModel requires a nonempty execution identity before mapping.
// Image capability belongs to the final selected route and is validated after
// provider mapping, allowing configured aliases to reach their declared target.
func ValidateImageModel(model string) error {
	if strings.TrimSpace(model) == "" {
		return fmt.Errorf("images endpoint requires a model")
	}
	return nil
}

// NormalizeImageSizeTier delegates dimension/tier recognition to billing
// pricing. Empty, auto or unrecognized size uses the shared 2K billing
// default; callers retain the input spelling separately for evidence.
func NormalizeImageSizeTier(size string) string {
	return pricing.NormalizeImageBillingTierOrDefault(size)
}

// ResolveImageModels validates the resolved request and mapped provider model.
// The admitted group supplies missing identities before this call.
func ResolveImageModels(requested, groupMapped string, resolve func(string) string) (string, string, error) {
	model := strings.TrimSpace(requested)
	if mapped := strings.TrimSpace(groupMapped); mapped != "" {
		model = mapped
	}
	if err := ValidateImageModel(model); err != nil {
		return "", "", err
	}
	upstream := resolve(model)
	if err := ValidateImageModel(upstream); err != nil {
		return "", "", err
	}
	return model, upstream, nil
}

// ImageOutcome selects retained image count from observed output, requested
// count, transport format and failure state. API-key failures retain positive
// completed-image observations in either client mode; OAuth failures retain
// them only for streaming clients under the Responses conversion policy.
//
// Successful OAuth, nonstream or non-SSE handling can use requested count
// when observation is nonpositive. Successful API-key SSE keeps its
// observed count, including zero, and still returns true. Callers therefore
// distinguish retention from a positive count before deciding whether image
// completion observations are available.
func ImageOutcome(stream, oauth, eventStream bool, requested, observed int, failure error) (int, bool) {
	// Native streams can feed buffered clients, and URL conversion can fail
	// after generation. Retain their observed completions while keeping OAuth's
	// existing buffered failure policy and never substituting requested counts.
	if failure != nil && (observed <= 0 || (oauth && !stream)) {
		return 0, false
	}
	count := observed
	// Use requested count only for successful eligible transports with no
	// positive observation, while API-key SSE must keep the image count
	// actually observed.
	if failure == nil && count <= 0 && (oauth || !stream || !eventStream) {
		count = requested
	}
	return count, true
}
