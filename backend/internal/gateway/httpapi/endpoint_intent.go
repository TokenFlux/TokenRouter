package httpapi

import (
	"net/http"
	"strings"
)

// endpoint_intent.go classifies endpoint paths and methods for funding bypass
// and non-consuming request admission.
// Existing task resources and usage reads have different admission needs from
// new inference. Path and method classifiers identify those operations before
// consumption and request-limit checks.

// IsAPIKeyNonConsumingRequest identifies routes exempt from member and key request-limit checks.
// Unknown paths retain those checks. Matching removes trailing slashes; GET
// model suffixes, usage endpoints, existing video task reads, and POST Messages
// count-token suffixes qualify. This classification is separate from the
// narrower billing-bypass selection.
func IsAPIKeyNonConsumingRequest(method, path string) bool {
	path = strings.TrimRight(path, "/")
	if IsAPIKeyUsageRequest(method, path) {
		return true
	}
	if method == http.MethodGet {
		if strings.HasSuffix(path, "/models") || IsGrokVideoTaskRead(method, path) {
			return true
		}
	}
	if method == http.MethodPost && strings.HasSuffix(path, "/messages/count_tokens") {
		return true
	}
	return false
}

// IsAPIKeyUsageRequest identifies the two Claude-style key usage endpoints.
// They expose key state even when subscription or key quotas are exhausted.
// Only GET on the supported usage paths qualifies after trailing slashes are
// removed; other methods or similar endpoint names keep their ordinary admission path.
func IsAPIKeyUsageRequest(method, path string) bool {
	if method != http.MethodGet {
		return false
	}
	switch strings.TrimRight(path, "/") {
	case "/v1/usage", "/antigravity/v1/usage":
		return true
	default:
		return false
	}
}
