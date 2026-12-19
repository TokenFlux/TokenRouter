package httpapi

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// TestNormalizeGroupAvailabilityProbeConfig exercises disabled and enabled
// probe inputs, including explicit zero retries. It checks normalized values
// and rejects missing required text, invalid timing/retry bounds, oversized
// User-Agent values, and injected header characters.
func TestNormalizeGroupAvailabilityProbeConfig(t *testing.T) {
	tests := []struct {
		name    string                                  // normalization scenario display name
		input   accessview.GroupAvailabilityProbeConfig // submitted probe configuration value
		want    accessview.GroupAvailabilityProbeConfig // expected normalized configuration value
		wantErr bool                                    // expected configuration rejection flag
	}{
		{
			name:  "disabled clears detail fields",
			input: accessview.GroupAvailabilityProbeConfig{Enabled: false, ModelID: "gpt-5.4", Prompt: "hi", IntervalMinutes: 10, TimeoutSeconds: 10, MaxRetries: groupAvailabilityProbeRetryPointer(2), UserAgent: "probe/1.0"},
			want:  accessview.GroupAvailabilityProbeConfig{},
		},
		{
			name:  "enabled applies defaults and trims strings",
			input: accessview.GroupAvailabilityProbeConfig{Enabled: true, ModelID: " gpt-5.4 ", Prompt: " hi ", UserAgent: " probe/1.0 "},
			want: accessview.GroupAvailabilityProbeConfig{
				Enabled:         true,
				ModelID:         "gpt-5.4",
				Prompt:          "hi",
				IntervalMinutes: routing.DefaultGroupAvailabilityProbeIntervalMinutes,
				TimeoutSeconds:  routing.DefaultGroupAvailabilityProbeTimeoutSeconds,
				MaxRetries:      groupAvailabilityProbeRetryPointer(routing.DefaultGroupAvailabilityProbeMaxRetries),
				UserAgent:       "probe/1.0",
			},
		},
		{
			name:  "enabled preserves explicit zero retries",
			input: accessview.GroupAvailabilityProbeConfig{Enabled: true, ModelID: "gpt-5.4", Prompt: "hi", MaxRetries: groupAvailabilityProbeRetryPointer(0)},
			want: accessview.GroupAvailabilityProbeConfig{
				Enabled:         true,
				ModelID:         "gpt-5.4",
				Prompt:          "hi",
				IntervalMinutes: routing.DefaultGroupAvailabilityProbeIntervalMinutes,
				TimeoutSeconds:  routing.DefaultGroupAvailabilityProbeTimeoutSeconds,
				MaxRetries:      groupAvailabilityProbeRetryPointer(0),
			},
		},
		{
			name:    "enabled requires model",
			input:   accessview.GroupAvailabilityProbeConfig{Enabled: true, Prompt: "hi"},
			wantErr: true,
		},
		{
			name:    "enabled requires prompt",
			input:   accessview.GroupAvailabilityProbeConfig{Enabled: true, ModelID: "gpt-5.4"},
			wantErr: true,
		},
		{
			name:    "rejects too short interval",
			input:   accessview.GroupAvailabilityProbeConfig{Enabled: true, ModelID: "gpt-5.4", Prompt: "hi", IntervalMinutes: -1},
			wantErr: true,
		},
		{
			name:    "rejects too short timeout",
			input:   accessview.GroupAvailabilityProbeConfig{Enabled: true, ModelID: "gpt-5.4", Prompt: "hi", TimeoutSeconds: 1},
			wantErr: true,
		},
		{
			name:    "rejects negative retries",
			input:   accessview.GroupAvailabilityProbeConfig{Enabled: true, ModelID: "gpt-5.4", Prompt: "hi", MaxRetries: groupAvailabilityProbeRetryPointer(-1)},
			wantErr: true,
		},
		{
			name:    "rejects too many retries",
			input:   accessview.GroupAvailabilityProbeConfig{Enabled: true, ModelID: "gpt-5.4", Prompt: "hi", MaxRetries: groupAvailabilityProbeRetryPointer(routing.MaxGroupAvailabilityProbeMaxRetries + 1)},
			wantErr: true,
		},
		{
			name:    "rejects too long user agent",
			input:   accessview.GroupAvailabilityProbeConfig{Enabled: true, ModelID: "gpt-5.4", Prompt: "hi", UserAgent: strings.Repeat("a", routing.MaxGroupAvailabilityProbeUserAgentLength+1)},
			wantErr: true,
		},
		{
			name:    "rejects invalid user agent header characters",
			input:   accessview.GroupAvailabilityProbeConfig{Enabled: true, ModelID: "gpt-5.4", Prompt: "hi", UserAgent: "probe/1.0\r\nx-test: injected"},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := routing.NormalizeGroupAvailabilityProbeConfig(tt.input)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("normalizeGroupAvailabilityProbeConfig() expected error")
				}
				return
			}
			if err != nil {
				t.Fatalf("normalizeGroupAvailabilityProbeConfig() error = %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("normalizeGroupAvailabilityProbeConfig() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestNormalizeGroupAvailabilityProbeConfigForAdminWriteReturnsBadRequest
// submits a retry count above the allowed bound. It checks that the
// administrator write wrapper returns HTTP 400 with
// INVALID_AVAILABILITY_PROBE_CONFIG as its reason.
func TestNormalizeGroupAvailabilityProbeConfigForAdminWriteReturnsBadRequest(t *testing.T) {
	_, err := routing.NormalizeGroupAvailabilityProbeConfigForAdminWrite(accessview.GroupAvailabilityProbeConfig{
		Enabled:    true,
		ModelID:    "gpt-5.4",
		Prompt:     "hi",
		MaxRetries: groupAvailabilityProbeRetryPointer(routing.MaxGroupAvailabilityProbeMaxRetries + 1),
	})

	if httpx.ErrorCode(err) != http.StatusBadRequest {
		t.Fatalf("normalizeGroupAvailabilityProbeConfigForAdminWrite() status = %d, want %d", httpx.ErrorCode(err), http.StatusBadRequest)
	}
	if apperror.Reason(err) != routing.InvalidGroupAvailabilityProbeConfigReason {
		t.Fatalf("normalizeGroupAvailabilityProbeConfigForAdminWrite() reason = %q, want %q", apperror.Reason(err), routing.InvalidGroupAvailabilityProbeConfigReason)
	}
}

// groupAvailabilityProbeRetryPointer allocates a retry value for
// optional-count normalization assertions.
func groupAvailabilityProbeRetryPointer(value int) *int {
	return &value
}
