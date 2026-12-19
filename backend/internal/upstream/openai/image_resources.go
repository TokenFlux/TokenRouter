package openai

import "strings"

// image_resources.go defines shared OpenAI image/error byte-budget constants
// and string-selection utilities.

// ImageErrorBodyReadLimit and OpenAIImageMaxDownloadBytes bound error-body and
// image-download reads across OpenAI upstream clients and backfill helpers.
const (
	ImageErrorBodyReadLimit     int64 = 512 << 10
	OpenAIImageMaxDownloadBytes       = 20 << 20 // 20 MiB per image download
)

// FirstNonEmptyString returns the first nonblank string after trimming
// surrounding whitespace. Nonstring values and blank strings are skipped, and
// an absent usable value returns empty text for caller-specific default
// selection.
func FirstNonEmptyString(values ...any) string {
	for _, value := range values {
		if s, ok := value.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}
