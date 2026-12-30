package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/server/adminapi"
	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// admin_access.go checks the matched operation and applies a per-request
// projection after cached DTOs have been built. No shared response is mutated.

// @project-doc docs/domains/identity_and_tenancy.md#admin_authorization
func authorizeDelegated(c *gin.Context, a identity.AdminAccess) bool {
	op := adminapi.Match(c.Request.Method, c.FullPath())
	if !DelegableOperation(a, op) {
		httpx.AbortWithError(c, 403, "ADMIN_PERMISSION_DENIED", "Operation not granted")
		return false
	}
	if op.Module == "dashboard" && !a.Allows("dashboard.users_trend.list") {
		q := c.Request.URL.Query()
		if q.Has("user_id") || q.Has("api_key_id") || q.Has("team_id") || (q.Has("include_users_trend") && q.Get("include_users_trend") != "false" && q.Get("include_users_trend") != "0") {
			httpx.AbortWithError(c, 403, "ADMIN_PERMISSION_DENIED", "Individual usage is not granted")
			return false
		}
	}
	authctx.WithAccess(c, a)
	if op.Access != adminapi.OwnMCP {
		c.Header("Cache-Control", "private, no-store")
		c.Request.Header.Del("If-None-Match")
		httpx.SetResponseProjection(c, func(value any) (any, error) { return projectAdminResponse(a, op, value) })
	}
	return true
}

func projectAdminResponse(a identity.AdminAccess, op *adminapi.Operation, value any) (any, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var result any
	if err = decoder.Decode(&result); err != nil {
		return nil, err
	}
	filterAdminFields(a, op, result)
	return result, nil
}

func filterAdminFields(a identity.AdminAccess, op *adminapi.Operation, value any) {
	switch data := value.(type) {
	case []any:
		for _, item := range data {
			filterAdminFields(a, op, item)
		}
	case map[string]any:
		_, provider := data["platform"]
		for name, child := range data {
			if !visibleAdminField(a, op, provider, name, child) {
				delete(data, name)
				continue
			}
			filterAdminFields(a, op, child)
		}
	}
}

func visibleAdminField(a identity.AdminAccess, op *adminapi.Operation, provider bool, name string, value any) bool {
	key := strings.ToLower(name)
	switch key {
	case "ip", "client_ip", "request_ip", "last_ip", "last_used_ip", "ip_address", "remote_addr", "ip_whitelist", "ip_blacklist", "source_ip", "login_ip":
		return a.Allows(identity.AdminIP)
	case "provider_rate_multiplier", "provider_stats_cost", "provider_cost", "today_provider_cost", "total_provider_cost", "upstream_cost", "provider_billed", "provider_actual_cost", "profit", "margin":
		return a.Allows(identity.AdminCosts)
	case "window_cost_limit", "window_cost_sticky_reserve", "current_window_cost":
		return a.Allows(identity.AdminCosts)
	case "rate_multiplier":
		return !provider && op.Module != "providers" || a.Allows(identity.AdminCosts)
	case "key", "api_key", "api_key_value", "api_key_raw":
		if _, isText := value.(string); isText {
			if op.Module == "providers" || op.Module == "settings" || op.Module == "risk-control" {
				return a.Allows(identity.AdminSecrets)
			}
			return a.Allows(identity.AdminKeys)
		}
	case "credential_extras", "sso_token", "wechat_resume_token", "resume_token", "credentials", "access_token", "refresh_token", "token", "authorization", "secret", "client_secret", "api_secret", "password", "auth_token", "session_token", "session_cookie", "cookies", "cookie", "proxy_password", "private_key", "secret_key", "encrypted_credentials":
		return a.Allows(identity.AdminSecrets)
	case "extra", "config":
		if provider || op.Module == "payment" || op.Module == "providers" {
			return a.Allows(identity.AdminSecrets)
		}
	case "code", "billing_snapshot", "payment_trade_no", "payment_invoice_id", "recharge_code", "redeem_code", "pay_url", "qr_code", "qr_code_img", "payment_invoice_url", "payment_invoice_pdf_url", "invoice_url", "invoice_pdf_url", "src_url", "audit_logs", "payment_details", "provider_snapshot", "receipt_url":
		return a.Allows(identity.AdminPayment)
	case "request_body", "response_body", "request_headers", "response_headers", "raw_body", "upstream_body", "user_agent", "error_detail", "request_payload", "response_payload":
		return a.Allows(identity.AdminDetails)
	case "users_ranking", "top_users", "top_payers", "user_rankings":
		return a.Allows("dashboard.users_ranking.list")
	case "users_trend":
		return a.Allows("dashboard.users_trend.list")
	}
	return true
}

// runAdminRequest keeps long-lived management streams tied to live authority.
// The watcher owns no Gin values and is cancelled when the handler returns.
func runAdminRequest(c *gin.Context, allowed func(context.Context, *adminapi.Operation) bool) {
	op := adminapi.Match(c.Request.Method, c.FullPath())
	if op == nil || (op.Response != adminapi.ResponseSSE && op.HTTPUpgrade == "") {
		c.Next()
		return
	}
	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()
	c.Request = c.Request.WithContext(ctx)
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !allowed(ctx, op) {
					cancel()
					return
				}
			}
		}
	}()
	c.Next()
}
