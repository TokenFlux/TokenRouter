package httpapi

import (
	"net/http"
	"strings"
)

// ws_upgrade.go detects WebSocket upgrades during authorization and
// protocol-specific connection admission.

// IsResponsesWSUpgrade checks upgrade intent in an HTTP request. Nil requests
// return false; Upgrade must equal websocket after trimming and case folding,
// while Connection uses a case-insensitive substring check for upgrade.
func IsResponsesWSUpgrade(r *http.Request) bool {
	if r == nil {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		return false
	}
	return strings.Contains(strings.ToLower(strings.TrimSpace(r.Header.Get("Connection"))), "upgrade")
}
