package notification

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/notification/contract"
)

// risk.go formats moderation observations into violation and account-disabled
// email requests.
// Moderation notices format an already recorded log or session warning into
// event variables and source identity. The shared mailer resolves language and
// sends the selected notice; these adapters report the provided risk observation
// and do not choose whether a request is blocked or an account is disabled.

// RiskDelivery maps moderation observations into localized user notification requests through the mailer.
type RiskDelivery struct {
	emailService *Mailer // assembled event mailer
}

// NewRiskDelivery binds the event mailer used for moderation and session-risk user notices.
// Notice wrappers require this mailer when invoked. Construction retains the
// supplied pointer and performs no settings reads, credential work, or transport operations.
func NewRiskDelivery(mail *Mailer) *RiskDelivery {
	return &RiskDelivery{emailService: mail}
}

// SendViolationEmail sends a content-violation notice identified by the supplied risk log.
// log is required because its address is read before helper normalization. A nil
// policy supplies zero threshold variables; the mailer selects language and transport,
// and the source ID permits notification deduplication when the log ID is positive.
func (s *RiskDelivery) SendViolationEmail(ctx context.Context, cfg *contract.RiskPolicy, log *contract.RiskLog) error {
	return s.emailService.SendUserNotification(ctx, SendRequest{
		Event: NotificationEmailEventContentModerationViolation, RecipientEmail: log.UserEmail,
		RecipientName: EmailRecipientName(log.UserEmail), UserID: contentModerationEmailUserID(log),
		SourceType: "content_moderation", SourceID: contentModerationEmailSourceID(log), Variables: contentModerationEmailVariables(log, cfg),
	})
}

// SendAccountDisabledEmail sends the account-disabled event using the provided content-moderation log.
// log is required for recipient lookup; policy can be nil for zero threshold
// variables. This operation reports the caller's disabled outcome and returns the
// mailer's error without applying or undoing any account-status change.
func (s *RiskDelivery) SendAccountDisabledEmail(ctx context.Context, cfg *contract.RiskPolicy, log *contract.RiskLog) error {
	return s.emailService.SendUserNotification(ctx, SendRequest{
		Event: NotificationEmailEventContentModerationDisabled, RecipientEmail: log.UserEmail,
		RecipientName: EmailRecipientName(log.UserEmail), UserID: contentModerationEmailUserID(log),
		SourceType: "content_moderation", SourceID: contentModerationEmailSourceID(log), Variables: contentModerationEmailVariables(log, cfg),
	})
}

// SendCyberAccountDisabledEmail sends an account-disabled event with session-warning source identity.
// warning is required for its recipient. The optional policy supplies CyberBanThreshold;
// shared variable preparation uses the cyber category and its own source type so
// session and content logs with equal IDs remain distinct notification sources.
func (s *RiskDelivery) SendCyberAccountDisabledEmail(ctx context.Context, cfg *contract.RiskPolicy, warning *contract.RiskWarning) error {
	return s.emailService.SendUserNotification(ctx, SendRequest{
		Event: NotificationEmailEventContentModerationDisabled, RecipientEmail: warning.UserEmail,
		RecipientName: EmailRecipientName(warning.UserEmail), UserID: contentModerationCyberEmailUserID(warning),
		SourceType: "content_moderation_cyber", SourceID: contentModerationCyberEmailSourceID(warning), Variables: contentModerationCyberEmailVariables(warning, cfg),
	})
}

// contentModerationEmailUserID returns the log's pointed account identifier or zero when absent.
// It does not validate positivity; the assembled recipient-language reader treats
// positive IDs as account lookup and nonpositive values as email-based lookup input.
func contentModerationEmailUserID(log *contract.RiskLog) int64 {
	if log == nil || log.UserID == nil {
		return 0
	}
	return *log.UserID
}

// contentModerationEmailSourceID returns decimal source text for a positive recorded log ID.
// Nil logs and nonpositive IDs return empty, causing source-backed marker handling
// to be skipped when the wrapper supplies that missing identity to notification delivery.
func contentModerationEmailSourceID(log *contract.RiskLog) string {
	if log == nil || log.ID <= 0 {
		return ""
	}
	return fmt.Sprintf("%d", log.ID)
}

// contentModerationEmailVariables returns a new notice map from optional log and policy values.
// Missing fields use current UTC time, dash labels, and zero-valued numeric text.
// Nonzero log time and nonblank group/category override those defaults; score is
// formatted to three decimals and policy threshold is displayed as supplied.
func contentModerationEmailVariables(log *contract.RiskLog, cfg *contract.RiskPolicy) map[string]string {
	variables := map[string]string{
		"triggered_at":        time.Now().UTC().Format(time.RFC3339),
		"group_name":          "-",
		"moderation_category": "-",
		"moderation_score":    "0.000",
		"violation_count":     "0",
		"ban_threshold":       "0",
	}
	if log != nil {
		if !log.CreatedAt.IsZero() {
			variables["triggered_at"] = log.CreatedAt.UTC().Format(time.RFC3339)
		}
		if strings.TrimSpace(log.GroupName) != "" {
			variables["group_name"] = strings.TrimSpace(log.GroupName)
		}
		if strings.TrimSpace(log.HighestCategory) != "" {
			variables["moderation_category"] = strings.TrimSpace(log.HighestCategory)
		}
		// The notice rounds recorded moderation scores to three decimals.
		variables["moderation_score"] = fmt.Sprintf("%.3f", log.HighestScore)
		variables["violation_count"] = fmt.Sprintf("%d", log.ViolationCount)
	}
	if cfg != nil {
		variables["ban_threshold"] = fmt.Sprintf("%d", cfg.BanThreshold)
	}
	return variables
}

// contentModerationCyberEmailUserID returns the warning's pointed account identifier or zero when absent.
// The helper retains nonpositive pointed values, leaving the assembled recipient
// reader to choose email lookup when no positive account ID was supplied.
func contentModerationCyberEmailUserID(warning *contract.RiskWarning) int64 {
	if warning == nil || warning.UserID == nil {
		return 0
	}
	return *warning.UserID
}

// contentModerationCyberEmailSourceID returns decimal source text for a positive session-warning identifier.
// Nil or nonpositive input yields an empty identity, so its assembled notification
// request does not select source-key coordination or delivery-marker lookup.
func contentModerationCyberEmailSourceID(warning *contract.RiskWarning) string {
	if warning == nil || warning.ID <= 0 {
		return ""
	}
	return fmt.Sprintf("%d", warning.ID)
}

// contentModerationCyberEmailVariables returns a fresh session-notice variable map with cyber category.
// Nonzero warning time and nonblank group replace current UTC/dash defaults, while
// score and violation count remain zero text. A supplied policy replaces the
// cyber ban threshold; warning ViolationCount and ProviderName are not rendered by this helper.
func contentModerationCyberEmailVariables(warning *contract.RiskWarning, cfg *contract.RiskPolicy) map[string]string {
	variables := map[string]string{
		"triggered_at":        time.Now().UTC().Format(time.RFC3339),
		"group_name":          "-",
		"moderation_category": "cyber",
		"moderation_score":    "0.000",
		"violation_count":     "0",
		"ban_threshold":       "0",
	}
	if warning != nil {
		if !warning.CreatedAt.IsZero() {
			variables["triggered_at"] = warning.CreatedAt.UTC().Format(time.RFC3339)
		}
		if strings.TrimSpace(warning.GroupName) != "" {
			variables["group_name"] = strings.TrimSpace(warning.GroupName)
		}
	}
	if cfg != nil {
		variables["ban_threshold"] = fmt.Sprintf("%d", cfg.CyberBanThreshold)
	}
	return variables
}
