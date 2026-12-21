package dto

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// mappers_test.go verifies user and administrator usage DTO conversion, cache
// lifetime normalization, and export filter scoping. Usage response conversion
// selects client model names, partitions historical cache-write counts into
// concrete TTL buckets, and restricts anomaly and outbound diagnostics to
// administrator responses.

// TestUsageLogFromService_AverageSpeedUsesStoredAttempt restores a buffered stream's
// persisted observations. User and administrator responses expose the same rounded
// TPS, while historical rows without timing retain an explicit JSON null.
func TestUsageLogFromService_AverageSpeedUsesStoredAttempt(t *testing.T) {
	var row usage.UsageLog
	require.NoError(t, json.Unmarshal([]byte(`{"Timings":{
		"ttft_mode":"first_event",
		"upstream_stream":true,
		"upstream_complete":true,
		"usage_complete":true,
		"values":{
			"upstream_started_ms":11103,
			"upstream_first_output_ms":26297,
			"upstream_last_output_ms":26297,
			"upstream_output_event_count":1
		}
	}}`), &row))
	row.OutputTokens = 119
	for _, got := range []*UsageLog{FromUsage(&row), &FromUsageAdmin(&row).UsageLog} {
		require.NotNil(t, got.TPS)
		require.Equal(t, 7.8, *got.TPS)
		body, marshalErr := json.Marshal(got)
		require.NoError(t, marshalErr)
		require.Contains(t, string(body), `"tps":7.8`)
	}
	row.Timings = nil
	for _, got := range []*UsageLog{FromUsage(&row), &FromUsageAdmin(&row).UsageLog} {
		require.Nil(t, got.TPS)
		body, marshalErr := json.Marshal(got)
		require.NoError(t, marshalErr)
		require.Contains(t, string(body), `"tps":null`)
	}
}

// TestUsageLogFromService_IncludesOpenAIWSMode supplies WebSocket and
// ordinary HTTP legacy flags. It requires user and administrator mappers to
// expose the corresponding OpenAIWSMode values.
func TestUsageLogFromService_IncludesOpenAIWSMode(t *testing.T) {
	t.Parallel()

	wsLog := &usage.UsageLog{
		RequestID:    "req_1",
		Model:        "gpt-5.3-codex",
		OpenAIWSMode: true,
	}
	httpLog := &usage.UsageLog{
		RequestID:    "resp_1",
		Model:        "gpt-5.3-codex",
		OpenAIWSMode: false,
	}

	require.True(t, FromUsage(wsLog).OpenAIWSMode)
	require.False(t, FromUsage(httpLog).OpenAIWSMode)
	require.True(t, FromUsageAdmin(wsLog).OpenAIWSMode)
	require.False(t, FromUsageAdmin(httpLog).OpenAIWSMode)
}

// TestUsageLogTimingFromService_MapsStages supplies first-byte offset,
// attempt count and connection reuse. It requires those observations to
// appear in the returned timing response.
func TestUsageLogTimingFromService_MapsStages(t *testing.T) {
	t.Parallel()

	var row usage.UsageLog
	require.NoError(t, json.Unmarshal([]byte(`{"Timings":{"values":{"upstream_first_response_byte_ms":1200,"upstream_request_original_bytes":4000,"upstream_request_compressed":1,"upstream_request_compression_status":7,"upstream_request_zstd_level":6,"upstream_request_compression_ms":0,"upstream_attempt_count":2,"upstream_connection_reused":1}}}`), &row))
	got := TimingFromUsage(&row)
	require.NotNil(t, got)
	require.Equal(t, int64(1200), *got.UpstreamFirstResponseByteMs)
	require.Equal(t, int64(4000), *got.UpstreamRequestOriginalBytes)
	require.Equal(t, int64(1), *got.UpstreamRequestCompressed)
	require.Equal(t, int64(7), *got.UpstreamRequestCompressionStatus)
	require.Equal(t, int64(6), *got.UpstreamRequestZstdLevel)
	require.Equal(t, int64(0), *got.UpstreamRequestCompressionMs)
	require.Equal(t, int64(2), *got.UpstreamAttemptCount)
	require.NotNil(t, got.UpstreamConnectionReused)
	require.True(t, *got.UpstreamConnectionReused)
}

// TestUsageLogFromService_PrefersRequestTypeForLegacyFields supplies explicit
// WS v2 beside false legacy flags. It requires both DTO forms to show ws_v2
// and true transport booleans.
func TestUsageLogFromService_PrefersRequestTypeForLegacyFields(t *testing.T) {
	t.Parallel()

	log := &usage.UsageLog{
		RequestID:    "req_2",
		Model:        "gpt-5.3-codex",
		RequestType:  usage.RequestTypeWSV2,
		Stream:       false,
		OpenAIWSMode: false,
	}

	userDTO := FromUsage(log)
	adminDTO := FromUsageAdmin(log)

	require.Equal(t, "ws_v2", userDTO.RequestType)
	require.True(t, userDTO.Stream)
	require.True(t, userDTO.OpenAIWSMode)
	require.Equal(t, "ws_v2", adminDTO.RequestType)
	require.True(t, adminDTO.Stream)
	require.True(t, adminDTO.OpenAIWSMode)
}

// TestUsageCleanupTaskFromService_RequestTypeMapping supplies a stream
// cleanup category as a stored integer pointer. It requires a nonnil task
// response with the stream text filter.
func TestUsageCleanupTaskFromService_RequestTypeMapping(t *testing.T) {
	t.Parallel()

	requestType := int16(usage.RequestTypeStream)
	task := &usage.UsageCleanupTask{
		ID:     1,
		Status: usage.UsageCleanupStatusPending,
		Filters: usage.UsageCleanupFilters{
			RequestType: &requestType,
		},
	}

	dtoTask := CleanupFromUsage(task)
	require.NotNil(t, dtoTask)
	require.NotNil(t, dtoTask.Filters.RequestType)
	require.Equal(t, "stream", *dtoTask.Filters.RequestType)
}

// TestUsageCleanupTaskFromService_PreservesTeamID converts a cleanup task carrying
// an optional team filter into its HTTP DTO representation. It requires the
// mapped task filters to retain the team identifier pointer so cleanup task cards
// can display team-scoped deletion tasks accurately.
func TestUsageCleanupTaskFromService_PreservesTeamID(t *testing.T) {
	t.Parallel()

	teamID := int64(42)
	task := &usage.UsageCleanupTask{
		ID:     2,
		Status: usage.UsageCleanupStatusPending,
		Filters: usage.UsageCleanupFilters{
			TeamID: &teamID,
		},
	}

	dtoTask := CleanupFromUsage(task)
	require.NotNil(t, dtoTask)
	require.NotNil(t, dtoTask.Filters.TeamID)
	require.Equal(t, teamID, *dtoTask.Filters.TeamID)
}

// TestRequestTypeStringPtrNil calls the request-type display wrapper with
// absent input. It requires a nil result so optional cleanup category text
// can remain absent.
func TestRequestTypeStringPtrNil(t *testing.T) {
	t.Parallel()
	require.Nil(t, requestTypeStringPtr(nil))
}

// TestUsageLogFromService_IncludesServiceTierForUserAndAdmin supplies
// priority tier and both endpoints. It checks shared inbound fields and
// administrator-only outbound endpoint and provider multiplier observations.
func TestUsageLogFromService_IncludesServiceTierForUserAndAdmin(t *testing.T) {
	t.Parallel()

	serviceTier := "priority"
	inboundEndpoint := "/v1/chat/completions"
	upstreamEndpoint := "/v1/responses"
	log := &usage.UsageLog{
		RequestID:              "req_3",
		Model:                  "gpt-5.4",
		ServiceTier:            &serviceTier,
		InboundEndpoint:        &inboundEndpoint,
		UpstreamEndpoint:       &upstreamEndpoint,
		ProviderRateMultiplier: f64Ptr(1.5),
	}

	userDTO := FromUsage(log)
	adminDTO := FromUsageAdmin(log)

	require.NotNil(t, userDTO.ServiceTier)
	require.Equal(t, serviceTier, *userDTO.ServiceTier)
	require.NotNil(t, userDTO.InboundEndpoint)
	require.Equal(t, inboundEndpoint, *userDTO.InboundEndpoint)
	require.Nil(t, userDTO.UpstreamEndpoint)
	require.NotNil(t, adminDTO.ServiceTier)
	require.Equal(t, serviceTier, *adminDTO.ServiceTier)
	require.NotNil(t, adminDTO.InboundEndpoint)
	require.Equal(t, inboundEndpoint, *adminDTO.InboundEndpoint)
	require.NotNil(t, adminDTO.UpstreamEndpoint)
	require.Equal(t, upstreamEndpoint, *adminDTO.UpstreamEndpoint)
	require.NotNil(t, adminDTO.ProviderRateMultiplier)
	// Allow floating-point representation differences within this asserted multiplier tolerance.
	require.InDelta(t, 1.5, *adminDTO.ProviderRateMultiplier, 1e-12)
}

// TestUsageLogFromService_IncludesRequestedEffort supplies distinct client
// and forwarded effort values. It checks both DTO forms and requires the
// requested effort field in user JSON.
func TestUsageLogFromService_IncludesRequestedEffort(t *testing.T) {
	t.Parallel()
	requested := "max"
	forwarded := "xhigh"
	log := &usage.UsageLog{
		RequestID:                "req_reasoning_mapping",
		Model:                    "gpt-5.4",
		RequestedReasoningEffort: &requested,
		ReasoningEffort:          &forwarded,
	}

	userDTO := FromUsage(log)
	adminDTO := FromUsageAdmin(log)
	require.Equal(t, forwarded, *userDTO.ReasoningEffort)
	require.Equal(t, requested, *userDTO.RequestedReasoningEffort)
	require.Equal(t, forwarded, *adminDTO.ReasoningEffort)
	require.Equal(t, requested, *adminDTO.RequestedReasoningEffort)

	userJSON, err := json.Marshal(userDTO)
	require.NoError(t, err)
	require.Contains(t, string(userJSON), "requested_reasoning_effort")
}

// TestUsageLogFromService_PreservesEquivalentRequestedEffort supplies the
// same effort text in both source fields. It requires the administrator
// requested-effort pointer and exact supplied spelling.
func TestUsageLogFromService_PreservesEquivalentRequestedEffort(t *testing.T) {
	t.Parallel()
	effort := "x-high"
	log := &usage.UsageLog{RequestedReasoningEffort: &effort, ReasoningEffort: &effort}
	adminDTO := FromUsageAdmin(log)
	require.NotNil(t, adminDTO.RequestedReasoningEffort)
	require.Equal(t, effort, *adminDTO.RequestedReasoningEffort)
}

// TestUsageLogFromService_UsesRequestedModelAndKeepsUpstreamAdminOnly
// supplies client and outbound model observations. It checks the client
// display name in both forms and administrator-only encoded diagnostics.
func TestUsageLogFromService_UsesRequestedModelAndKeepsUpstreamAdminOnly(t *testing.T) {
	t.Parallel()

	responseModel := "claude-runtime"
	mismatch := true
	upstreamModel := "claude-sonnet-4-20250514"
	log := &usage.UsageLog{
		RequestID:             "req_4",
		Model:                 upstreamModel,
		RequestedModel:        "claude-sonnet-4",
		UpstreamModel:         &upstreamModel,
		UpstreamResponseModel: &responseModel,
		UpstreamModelMismatch: &mismatch,
	}

	userDTO := FromUsage(log)
	adminDTO := FromUsageAdmin(log)

	require.Equal(t, "claude-sonnet-4", userDTO.Model)
	require.Equal(t, "claude-sonnet-4", adminDTO.Model)

	userJSON, err := json.Marshal(userDTO)
	require.NoError(t, err)
	require.NotContains(t, string(userJSON), "upstream_model")
	require.NotContains(t, string(userJSON), "upstream_response_model")
	require.NotContains(t, string(userJSON), "upstream_model_mismatch")

	require.Equal(t, &responseModel, adminDTO.UpstreamResponseModel)
	require.Equal(t, &mismatch, adminDTO.UpstreamModelMismatch)
	adminJSON, err := json.Marshal(adminDTO)
	require.NoError(t, err)
	require.Contains(t, string(adminJSON), `"upstream_model":"claude-sonnet-4-20250514"`)
}

// TestUsageLogFromService_KeepsUserBillingAndIPWithoutAdminCostFields
// supplies charged costs, IP and provider-cost inputs. It checks user billing
// values and requires provider cost keys to remain absent.
func TestUsageLogFromService_KeepsUserBillingAndIPWithoutAdminCostFields(t *testing.T) {
	t.Parallel()

	ipAddress := "203.0.113.10"
	providerRateMultiplier := 1.5
	providerStatsCost := 0.21
	log := &usage.UsageLog{
		RequestID:              "req_user_visible_billing",
		Model:                  "gpt-5.4",
		InputCost:              0.01,
		OutputCost:             0.02,
		CacheCreationCost:      0.03,
		CacheReadCost:          0.04,
		TotalCost:              0.10,
		ActualCost:             0.08,
		RateMultiplier:         0.8,
		IPAddress:              &ipAddress,
		ProviderRateMultiplier: &providerRateMultiplier,
		ProviderStatsCost:      &providerStatsCost,
	}

	userDTO := FromUsage(log)
	require.Equal(t, 0.01, userDTO.InputCost)
	require.Equal(t, 0.02, userDTO.OutputCost)
	require.Equal(t, 0.03, userDTO.CacheCreationCost)
	require.Equal(t, 0.04, userDTO.CacheReadCost)
	require.Equal(t, 0.10, userDTO.TotalCost)
	require.Equal(t, 0.08, userDTO.ActualCost)
	require.Equal(t, 0.8, userDTO.RateMultiplier)
	require.NotNil(t, userDTO.IPAddress)
	require.Equal(t, ipAddress, *userDTO.IPAddress)

	userJSON, err := json.Marshal(userDTO)
	require.NoError(t, err)
	require.NotContains(t, string(userJSON), "provider_rate_multiplier")
	require.NotContains(t, string(userJSON), "provider_stats_cost")
	require.NotContains(t, string(userJSON), "provider_cost")
}

// TestUsageLogFromService_FallsBackToLegacyModelWhenRequestedModelMissing
// supplies only the stored model name. It requires both response forms to use
// that name as their displayed model.
func TestUsageLogFromService_FallsBackToLegacyModelWhenRequestedModelMissing(t *testing.T) {
	t.Parallel()

	log := &usage.UsageLog{
		RequestID: "req_legacy",
		Model:     "claude-3",
	}

	userDTO := FromUsage(log)
	adminDTO := FromUsageAdmin(log)

	require.Equal(t, "claude-3", userDTO.Model)
	require.Equal(t, "claude-3", adminDTO.Model)
}

// TestUsageLogFromService_IncludesImageBillingMetadataForUserAndAdmin
// supplies observed image sizes and a size-count map. It requires both
// response forms to carry the fixture's image metadata values.
func TestUsageLogFromService_IncludesImageBillingMetadataForUserAndAdmin(t *testing.T) {
	t.Parallel()

	imageSize := "4K"
	inputSize := "1024x1024"
	outputSize := "3840x2160"
	source := "output"
	log := &usage.UsageLog{
		RequestID:          "req_image_metadata",
		Model:              "gpt-image-2",
		ImageCount:         2,
		ImageSize:          &imageSize,
		ImageInputSize:     &inputSize,
		ImageOutputSize:    &outputSize,
		ImageSizeSource:    &source,
		ImageSizeBreakdown: map[string]int{"4K": 2},
	}

	userDTO := FromUsage(log)
	adminDTO := FromUsageAdmin(log)

	for _, got := range []*UsageLog{userDTO, &adminDTO.UsageLog} {
		require.Equal(t, 2, got.ImageCount)
		require.NotNil(t, got.ImageSize)
		require.Equal(t, imageSize, *got.ImageSize)
		require.NotNil(t, got.ImageInputSize)
		require.Equal(t, inputSize, *got.ImageInputSize)
		require.NotNil(t, got.ImageOutputSize)
		require.Equal(t, outputSize, *got.ImageOutputSize)
		require.NotNil(t, got.ImageSizeSource)
		require.Equal(t, source, *got.ImageSizeSource)
		require.Equal(t, map[string]int{"4K": 2}, got.ImageSizeBreakdown)
	}
}

// TestUsageLogFromService_PreservesHistoricalMissingImageSize supplies a
// historical image count with absent size observations. It requires nil
// metadata and encoded image_size null rather than an invented size.
func TestUsageLogFromService_PreservesHistoricalMissingImageSize(t *testing.T) {
	t.Parallel()

	log := &usage.UsageLog{
		RequestID:  "req_legacy_image_missing_size",
		Model:      "gpt-image-2",
		ImageCount: 1,
		ImageSize:  nil,
	}

	dto := FromUsage(log)
	require.Equal(t, 1, dto.ImageCount)
	require.Nil(t, dto.ImageSize)
	require.Nil(t, dto.ImageInputSize)
	require.Nil(t, dto.ImageOutputSize)
	require.Nil(t, dto.ImageSizeSource)
	require.Nil(t, dto.ImageSizeBreakdown)

	body, err := json.Marshal(dto)
	require.NoError(t, err)
	require.Contains(t, string(body), `"image_size":null`)
	require.NotContains(t, string(body), `"image_size":"2K"`)
}

// TestExportFromUsage_ScopesUserAndAdminFiltersWithoutLeakingFilePath maps both
// user-scoped and administrator-scoped export tasks into HTTP DTOs. It verifies
// that user responses omit internal actor pinning and administrator selectors,
// administrator responses preserve them, and neither exposes FilePath.
func TestExportFromUsage_ScopesUserAndAdminFiltersWithoutLeakingFilePath(t *testing.T) {
	t.Parallel()

	require.Nil(t, ExportFromUsage(nil))

	start := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	uid := int64(42)
	providerID := int64(7)
	keyID := int64(9)
	reqType := int16(usage.RequestTypeStream)
	fileName := "usage_export.csv"
	filePath := "user/task_11.csv"

	userTask := &usage.UsageExportTask{
		ID:            11,
		Scope:         usage.UsageExportScopeUser,
		Status:        usage.UsageExportStatusSucceeded,
		CreatedBy:     uid,
		TotalRows:     120,
		ExportedRows:  120,
		FileName:      &fileName,
		FilePath:      &filePath,
		FileSizeBytes: 8192,
		Filters: usage.UsageExportFilters{
			StartTime:       start,
			EndTime:         end,
			Timezone:        "Asia/Shanghai",
			Locale:          usage.UsageExportLocaleZH,
			BalanceUnitName: "USD",
			RequestSource:   "system",
			UserID:          &uid,
			APIKeyID:        &keyID,
			ProviderID:      &providerID,
			RequestType:     &reqType,
		},
	}

	userDTO := ExportFromUsage(userTask)
	require.NotNil(t, userDTO)
	require.Nil(t, userDTO.Filters.UserID)
	require.Nil(t, userDTO.Filters.ProviderID)
	require.Empty(t, userDTO.Filters.RequestSource)
	require.Equal(t, &keyID, userDTO.Filters.APIKeyID)
	require.Equal(t, requestTypeStringPtr(&reqType), userDTO.Filters.RequestType)
	userJSON, err := json.Marshal(userDTO)
	require.NoError(t, err)
	require.NotContains(t, string(userJSON), "file_path")
	require.NotContains(t, string(userJSON), `"user_id"`)

	adminTask := *userTask
	adminTask.Scope = usage.UsageExportScopeAdmin
	adminDTO := ExportFromUsage(&adminTask)
	require.NotNil(t, adminDTO)
	require.Equal(t, &uid, adminDTO.Filters.UserID)
	require.Equal(t, &providerID, adminDTO.Filters.ProviderID)
	require.Equal(t, "system", adminDTO.Filters.RequestSource)
	adminJSON, err := json.Marshal(adminDTO)
	require.NoError(t, err)
	require.NotContains(t, string(adminJSON), "file_path")
}

// f64Ptr returns independent pointer storage for a floating-point mapper
// fixture.
func f64Ptr(value float64) *float64 {
	return &value
}

// requestTypeStringPtr delegates optional category display conversion to
// RequestTypeStringPtr. Nil inputs remain nil, while nonnil inputs use the
// helper's supported lowercase normalization for cleanup filter response
// tests.
func requestTypeStringPtr(v *int16) *string { return RequestTypeStringPtr(v) }

// TestUsageLogFromService_NormalizesCacheWriteBucketsAndScopesAnomalyToAdmin
// checks settled and pre-upgrade cache-write rows across Claude and OpenAI
// models. User DTOs must always expose concrete TTL buckets without leaking
// cache_write_anomaly, while administrator DTOs expose persisted or synthesized
// anomaly diagnostics.
func TestUsageLogFromService_NormalizesCacheWriteBucketsAndScopesAnomalyToAdmin(t *testing.T) {
	t.Parallel()

	t.Run("persisted anomaly stays admin-only", func(t *testing.T) {
		row := &usage.UsageLog{
			RequestID:             "req_settled_partial",
			Platform:              "anthropic",
			Model:                 "claude-sonnet-4-5",
			CacheCreationTokens:   311,
			CacheCreation5mTokens: 311,
			CacheCreation1hTokens: 0,
			CacheWriteAnomaly: &pricing.CacheWriteAnomaly{
				Kind:          "partial_breakdown",
				ReportedTotal: 311,
				Reported5m:    211,
			},
			ProtocolConversion: &telemetry.ProtocolConversion{
				Mode:             "ir_converted",
				ClientProtocol:   "anthropic_messages",
				UpstreamProtocol: "gemini_generate_content",
				Dialect:          "antigravity",
				ReplayScheme:     "antigravity_claude",
				LossCounts:       map[string]int{"replay_token_dropped": 2},
			},
		}
		userDTO := FromUsage(row)
		adminDTO := FromUsageAdmin(row)
		require.Equal(t, 311, userDTO.CacheCreation5mTokens)
		require.Zero(t, userDTO.CacheCreation1hTokens)
		userJSON, err := json.Marshal(userDTO)
		require.NoError(t, err)
		require.NotContains(t, string(userJSON), "cache_write_anomaly")
		require.NotContains(t, string(userJSON), "protocol_conversion")
		require.NotContains(t, string(userJSON), "antigravity_claude")

		require.NotNil(t, adminDTO.CacheWriteAnomaly)
		require.Equal(t, "partial_breakdown", adminDTO.CacheWriteAnomaly.Kind)
		require.Equal(t, 211, adminDTO.CacheWriteAnomaly.Reported5m)
		require.NotNil(t, adminDTO.ProtocolConversion)
		require.Equal(t, "ir_converted", adminDTO.ProtocolConversion.Mode)
		require.Equal(t, "antigravity", adminDTO.ProtocolConversion.Dialect)
		require.Equal(t, 2, adminDTO.ProtocolConversion.LossCounts["replay_token_dropped"])
	})

	t.Run("historical untagged claude and openai rows gain default short buckets", func(t *testing.T) {
		claudeRow := &usage.UsageLog{
			RequestID:           "req_hist_claude",
			Platform:            "anthropic",
			Model:               "claude-sonnet-4-5",
			CacheCreationTokens: 311,
		}
		claudeUser := FromUsage(claudeRow)
		claudeAdmin := FromUsageAdmin(claudeRow)
		require.Equal(t, 311, claudeUser.CacheCreation5mTokens)
		require.Zero(t, claudeUser.CacheCreation1hTokens)
		require.Nil(t, claudeUser.CacheCreation30mTokens)
		require.Nil(t, claudeAdmin.CacheWriteAnomaly)

		openAIRow := &usage.UsageLog{
			RequestID:           "req_hist_openai",
			Platform:            "openai",
			Model:               "gpt-5.4",
			CacheCreationTokens: 311,
		}
		openAIUser := FromUsage(openAIRow)
		openAIAdmin := FromUsageAdmin(openAIRow)
		require.NotNil(t, openAIUser.CacheCreation30mTokens)
		require.Equal(t, 311, *openAIUser.CacheCreation30mTokens)
		require.NotNil(t, openAIUser.CacheCreation12hTokens)
		require.Zero(t, *openAIUser.CacheCreation12hTokens)
		require.Zero(t, openAIUser.CacheCreation5mTokens)
		require.Nil(t, openAIAdmin.CacheWriteAnomaly)
	})

	t.Run("historical partial and duplicate rows normalize and synthesize admin anomaly", func(t *testing.T) {
		partialRow := &usage.UsageLog{
			RequestID:             "req_hist_partial",
			Platform:              "anthropic",
			Model:                 "claude-sonnet-4-5",
			CacheCreationTokens:   311,
			CacheCreation5mTokens: 0,
			CacheCreation1hTokens: 211,
		}
		partialUser := FromUsage(partialRow)
		partialAdmin := FromUsageAdmin(partialRow)
		require.Equal(t, 100, partialUser.CacheCreation5mTokens)
		require.Equal(t, 211, partialUser.CacheCreation1hTokens)
		require.NotNil(t, partialAdmin.CacheWriteAnomaly)
		require.Equal(t, "partial_breakdown", partialAdmin.CacheWriteAnomaly.Kind)

		dupRow := &usage.UsageLog{
			RequestID:             "req_hist_dup",
			Platform:              "anthropic",
			Model:                 "claude-sonnet-4-5",
			CacheCreationTokens:   10,
			CacheCreation5mTokens: 10,
			CacheCreation1hTokens: 10,
		}
		dupUser := FromUsage(dupRow)
		dupAdmin := FromUsageAdmin(dupRow)
		require.Equal(t, 10, dupUser.CacheCreationTokens)
		require.Equal(t, 10, dupUser.CacheCreation5mTokens+dupUser.CacheCreation1hTokens)
		require.NotNil(t, dupAdmin.CacheWriteAnomaly)
		require.Equal(t, "exceeds_total", dupAdmin.CacheWriteAnomaly.Kind)
	})
}

// TestUsageLogFromService_RedactsManagedCreativeKeySecret verifies that hidden
// server-managed execution credentials strip their raw Key material in user and
// administrator usage DTOs while ordinary user-created keys preserve their fields.
func TestUsageLogFromService_RedactsManagedCreativeKeySecret(t *testing.T) {
	t.Parallel()

	managedBy := "creative_studio"
	managedRow := &usage.UsageLog{
		RequestID: "req_creative_managed",
		Model:     "gpt-image-2.5",
		APIKey: &usage.KeyView{
			ID:        41,
			UserID:    7,
			Key:       "sk-secret-creative-managed-token",
			Name:      "creative-studio:12",
			ManagedBy: &managedBy,
		},
	}
	userManaged := FromUsage(managedRow)
	adminManaged := FromUsageAdmin(managedRow)
	require.NotNil(t, userManaged.APIKey)
	require.Empty(t, userManaged.APIKey.Key)
	require.Equal(t, "creative-studio:12", userManaged.APIKey.Name)
	require.NotNil(t, adminManaged.APIKey)
	require.Empty(t, adminManaged.APIKey.Key)

	regularRow := &usage.UsageLog{
		RequestID: "req_regular_key",
		Model:     "gpt-5.4",
		APIKey: &usage.KeyView{
			ID:     42,
			UserID: 7,
			Key:    "sk-regular-user-key",
			Name:   "Prod CLI",
		},
	}
	userRegular := FromUsage(regularRow)
	require.NotNil(t, userRegular.APIKey)
	require.Equal(t, "sk-regular-user-key", userRegular.APIKey.Key)
	require.Equal(t, "Prod CLI", userRegular.APIKey.Name)
}
