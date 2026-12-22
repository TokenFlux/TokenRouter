package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
)

// error_rules_test.go verifies administrative HTTP create and partial update
// handling for error passthrough rules, focusing on skip_sla defaults,
// preservation across omitted partial fields, and explicit clearing. It backs
// ErrorPassthroughService with an in-memory repository so handler JSON binding
// and persistence boundaries run without external storage.

// memoryErrorPassthroughRepo stores error rules in memory for HTTP handler
// unit tests without external database dependencies.
type memoryErrorPassthroughRepo struct {
	nextID int64                                       // monotonic rule ID sequence
	rules  map[int64]*errorpolicy.ErrorPassthroughRule // stored rules indexed by ID
}

// List returns cloned copies of all stored in-memory error rules.
func (r *memoryErrorPassthroughRepo) List(_ context.Context) ([]*errorpolicy.ErrorPassthroughRule, error) {
	out := make([]*errorpolicy.ErrorPassthroughRule, 0, len(r.rules))
	for _, rule := range r.rules {
		out = append(out, rule)
	}
	return errorpolicy.CloneRules(out), nil
}

// GetByID returns the stored rule for id, or nil when absent.
func (r *memoryErrorPassthroughRepo) GetByID(_ context.Context, id int64) (*errorpolicy.ErrorPassthroughRule, error) {
	rule, ok := r.rules[id]
	if !ok {
		return nil, nil
	}
	return errorpolicy.CloneRules([]*errorpolicy.ErrorPassthroughRule{rule})[0], nil
}

// Create assigns a new identifier, stores the rule, and returns a clone.
func (r *memoryErrorPassthroughRepo) Create(_ context.Context, rule *errorpolicy.ErrorPassthroughRule) (*errorpolicy.ErrorPassthroughRule, error) {
	r.nextID++
	stored := errorpolicy.CloneRules([]*errorpolicy.ErrorPassthroughRule{rule})[0]
	stored.ID = r.nextID
	r.rules[stored.ID] = stored
	return errorpolicy.CloneRules([]*errorpolicy.ErrorPassthroughRule{stored})[0], nil
}

// Update replaces an existing stored rule by ID and returns the updated clone.
func (r *memoryErrorPassthroughRepo) Update(_ context.Context, rule *errorpolicy.ErrorPassthroughRule) (*errorpolicy.ErrorPassthroughRule, error) {
	stored := errorpolicy.CloneRules([]*errorpolicy.ErrorPassthroughRule{rule})[0]
	r.rules[stored.ID] = stored
	return errorpolicy.CloneRules([]*errorpolicy.ErrorPassthroughRule{stored})[0], nil
}

// Delete removes the stored rule identified by id.
func (r *memoryErrorPassthroughRepo) Delete(_ context.Context, id int64) error {
	delete(r.rules, id)
	return nil
}

// TestErrorPassthroughHandler_CreateAndUpdateSkipSLA creates a rule with
// skip_sla enabled and sends partial updates that omit and later clear skip_sla.
// Omitting skip_sla must preserve true while an explicit false must clear it.
func TestErrorPassthroughHandler_CreateAndUpdateSkipSLA(t *testing.T) {
	gin.SetMode(gin.TestMode)

	repo := &memoryErrorPassthroughRepo{rules: map[int64]*errorpolicy.ErrorPassthroughRule{}}
	svc := errorpolicy.NewErrorPassthroughService(repo, nil)
	handler := NewErrorPassthroughHandler(svc)

	router := gin.New()
	router.POST("/rules", handler.Create)
	router.PUT("/rules/:id", handler.Update)

	createBody := `{"name":"context-limit","error_codes":[400],"skip_sla":true}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/rules", bytes.NewBufferString(createBody))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var createdResp struct {
		Data errorpolicy.ErrorPassthroughRule `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &createdResp))
	require.True(t, createdResp.Data.SkipSLA)
	require.False(t, createdResp.Data.SkipMonitoring)

	// Partial update omitting skip_sla must keep existing skip_sla=true.
	updateOmitBody := `{"priority":5}`
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/rules/1", bytes.NewBufferString(updateOmitBody))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var updatedResp struct {
		Data errorpolicy.ErrorPassthroughRule `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &updatedResp))
	require.Equal(t, 5, updatedResp.Data.Priority)
	require.True(t, updatedResp.Data.SkipSLA)

	// Explicit false must clear skip_sla while enabling skip_monitoring.
	updateClearBody := `{"skip_sla":false,"skip_monitoring":true}`
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/rules/1", bytes.NewBufferString(updateClearBody))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &updatedResp))
	require.False(t, updatedResp.Data.SkipSLA)
	require.True(t, updatedResp.Data.SkipMonitoring)
}

// TestErrorRuleCustomStatusRange verifies the same constraints on new and
// merged rules, including JSON numbers that cannot be decoded as integers.
func TestErrorRuleCustomStatusRange(t *testing.T) {
	repo := &memoryErrorPassthroughRepo{rules: map[int64]*errorpolicy.ErrorPassthroughRule{}}
	handler := NewErrorPassthroughHandler(errorpolicy.NewErrorPassthroughService(repo, nil))
	router := gin.New()
	router.POST("/rules", handler.Create)
	router.PUT("/rules/:id", handler.Update)
	for _, tc := range []struct {
		method, path, code string
		want               int
	}{
		{"POST", "/rules", "399", 400}, {"POST", "/rules", "400", 200}, {"PUT", "/rules/1", "599", 200}, {"PUT", "/rules/1", "600", 400}, {"PUT", "/rules/1", "413.5", 400},
	} {
		body := `{"name":"test","error_codes":[413],"passthrough_code":false,"response_code":` + tc.code + "}"
		req := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, tc.want, w.Code, w.Body.String())
	}
	require.Equal(t, 599, *repo.rules[1].ResponseCode)
}
