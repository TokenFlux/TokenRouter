package exchange

import (
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/images"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelinput"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// openai_images_backfill.go configures image URL downloads for optional base64
// response delivery.
// Image URL backfill is an optional API Key delivery conversion, using the
// selected provider's proxy and shared URL validator. The native downloader
// adds a per-request public-host restriction, preserves signed URL spelling
// and reports failed item indexes while leaving available response metadata
// for the client. Download contexts keep cancellation and transport policy while
// excluding these delivery exchanges from model-attempt diagnostics.

// imageBackfillOptions binds provider eligibility, URL validation and
// unauthenticated download transport for native backfill. A nil executor
// supplies no HTTP transport; a usable executor requires Requests. Provider
// failures log only provider ID and item index, while successful downloads
// reuse its configured proxy.
func (s *OpenAIImagesExecutor) imageBackfillOptions(provider *gatewayprovider.ExecutionProvider, parsed *ir.Request) openai.ImageBackfillOptions {
	var options openai.ImageBackfillOptions
	if s != nil && s.Requests != nil {
		options = images.OutputDownloader(provider, s.Requests, s.Requests.Transport)
	}
	options.Enabled = modelinput.ImagesURLToB64JSONEnabled(provider)
	if provider != nil {
		options.Failure = func(index int) {
			logging.LegacyPrintf("service.openai_gateway", "[OpenAI] Images b64_json backfill skipped provider_id=%d index=%d: image download or conversion failed", provider.Record.ID, index)
		}
	}
	if parsed != nil {
		options.Stream = parsed.Stream
		if parsed.Image != nil {
			options.ResponseFormat = parsed.Image.ResponseFormat
		}
	}
	return options
}
