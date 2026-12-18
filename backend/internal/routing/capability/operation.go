package capability

import "github.com/TokenFlux/TokenRouter/internal/protocol"

// operation.go binds the client's requested work to a single outbound protocol.
// Operation is internal. Its identity survives protocol conversion, including
// hosted image tools, search over Responses, and HTTP bridges for WS turns.

const (
	Conversation     Operation = "conversation"
	GenerateImage    Operation = "generate"
	EditImage        Operation = "edit"
	GenerateVideo    Operation = "video-generation"
	EditVideo        Operation = "video-edit"
	ExtendVideo      Operation = "video-extension"
	SynthesizeSpeech Operation = "synthesis"
	RecognizeSpeech  Operation = "recognition"
	VoiceResource    Operation = "voice-resource"
	RealtimeVoice    Operation = "realtime"
	ResponsesSession Operation = "responses-session"
	LiveSession      Operation = "live"
	CompactHistory   Operation = "compact"
	AlphaSearch      Operation = "alpha-search"
	WebSearch        Operation = "web-search"
	XSearch          Operation = "x-search"
	Search           Operation = "search"
	Fetch            Operation = "fetch"
	OCR              Operation = "ocr"
	Decision         Operation = "decision"
	Embedding        Operation = "embedding"

	// Follow-up operations use the original resource rather than a new job.
	VideoStatus  Operation = "video-status"
	VideoContent Operation = "video-content"
	LiveSideband Operation = "live-sideband"

	RequestLifecycle  Lifecycle = "request"
	JobLifecycle      Lifecycle = "job"
	SessionLifecycle  Lifecycle = "session"
	ResourceLifecycle Lifecycle = "resource"
)

// Operation identifies the effect of a request, independent of platform.
type Operation string

// Lifecycle identifies the owner of the operation beyond a single exchange.
type Lifecycle string

// ExecutionPlan contains the resolved protocol pair and operation for an
// attempt. The upstream protocol also distinguishes native WS from HTTP bridges.
// Body ownership, mutable transport state and credentials stay outside this value.
type ExecutionPlan struct {
	ClientProtocol   protocol.ProtocolID
	UpstreamProtocol protocol.ProtocolID
	Operation        Operation
}

// PlanExecution uses the admitted entry and candidate-specific image intent.
// A missing entry can occur in model-only lookups and must not imply a chat.
// @project-doc docs/interfaces/protocol_capabilities.md#group_protocol_routes
func PlanExecution(source, target protocol.ProtocolID, intent protocol.ImageIntent) ExecutionPlan {
	return ExecutionPlan{ClientProtocol: source, UpstreamProtocol: target, Operation: operationFor(source, intent)}
}

func operationFor(source protocol.ProtocolID, intent protocol.ImageIntent) Operation {
	switch source {
	case protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolGeminiGenerateContent, protocol.ProtocolQoderChat:
		if intent.Explicit {
			if intent.Edit {
				return EditImage
			}
			return GenerateImage
		}
		return Conversation
	case protocol.ProtocolImagesGenerations:
		return GenerateImage
	case protocol.ProtocolImagesEdits:
		return EditImage
	case protocol.ProtocolVideosGenerations:
		return GenerateVideo
	case protocol.ProtocolVideosEdits:
		return EditVideo
	case protocol.ProtocolVideosExtensions:
		return ExtendVideo
	case protocol.ProtocolTTS, protocol.ProtocolDeepSeekTTS:
		return SynthesizeSpeech
	case protocol.ProtocolSTT, protocol.ProtocolDeepSeekASR:
		return RecognizeSpeech
	case protocol.ProtocolCustomVoices:
		return VoiceResource
	case protocol.ProtocolVoiceRealtime:
		return RealtimeVoice
	case protocol.ProtocolResponsesWebSocket:
		return ResponsesSession
	case protocol.ProtocolLive:
		return LiveSession
	case protocol.ProtocolResponsesCompact:
		return CompactHistory
	case protocol.ProtocolAlphaSearch:
		return AlphaSearch
	case protocol.ProtocolWebSearch:
		return WebSearch
	case protocol.ProtocolXSearch:
		return XSearch
	case protocol.ProtocolDeepSeekSearch:
		return Search
	case protocol.ProtocolDeepSeekFetch:
		return Fetch
	case protocol.ProtocolDeepSeekOCR:
		return OCR
	case protocol.ProtocolSystemOne:
		return Decision
	case protocol.ProtocolEmbeddings:
		return Embedding
	default:
		return ""
	}
}

// Lifecycle preserves session ownership even when a WS turn uses an HTTP upstream.
func (o Operation) Lifecycle() Lifecycle {
	switch o {
	case GenerateVideo, EditVideo, ExtendVideo:
		return JobLifecycle
	case ResponsesSession, RealtimeVoice, LiveSession:
		return SessionLifecycle
	case VideoStatus, VideoContent, VoiceResource, LiveSideband:
		return ResourceLifecycle
	case Conversation, GenerateImage, EditImage, SynthesizeSpeech, RecognizeSpeech,
		CompactHistory, AlphaSearch, WebSearch, XSearch, Search, Fetch, OCR, Decision, Embedding:
		return RequestLifecycle
	default:
		return ""
	}
}

// IsImage includes image requests carried by non-Images endpoints.
func (o Operation) IsImage() bool { return o == GenerateImage || o == EditImage }

// ResponsesOverHTTP reports the chosen transport for a Responses turn.
// Consult the upstream protocol because a resumed session can have been
// admitted with a different client transport.
func (p ExecutionPlan) ResponsesOverHTTP() bool {
	return p.UpstreamProtocol == ProtocolOpenAIResponses
}
