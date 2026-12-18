package document

import "github.com/TokenFlux/TokenRouter/internal/protocol"

// upload.go classifies file-based extraction requests before buffering.
// The classification also applies when a caller supplies a wrong Content-Type,
// so untrusted PDF, image or audio content cannot enter parse diagnostics.

const (
	NoUpload Upload = iota
	OpticalRecognition
	AudioTranscription
)

// Upload identifies the input of a document or transcription operation.
// Speech synthesis and other JSON tools have no multipart upload.
type Upload uint8

// UploadFor recognizes endpoints with a bounded binary input.
func UploadFor(id protocol.ProtocolID) Upload {
	switch id {
	case protocol.ProtocolDeepSeekOCR:
		return OpticalRecognition
	case protocol.ProtocolDeepSeekASR:
		return AudioTranscription
	default:
		return NoUpload
	}
}

func (u Upload) Multipart() bool { return u != NoUpload }

// BodyLimit includes 100 MiB of media plus framing overhead. A zero limit
// leaves the enclosing gateway's existing body policy in force.
func (u Upload) BodyLimit() int64 {
	if u.Multipart() {
		return 104 << 20
	}
	return 0
}
