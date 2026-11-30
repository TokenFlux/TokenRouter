//go:build integration

package apikey_test

import (
	"math"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/pkg/pagination"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// Key list ordering is selected by the pagination request before rows are
// returned to the user. PostgreSQL suite cases check ascending names and
// descending IDs using two inserted keys whose expected orders differ from one
// another.

// TestListByUserID_SortByNameAsc inserts names in reverse alphabetical order in
// the suite transaction. An ascending name request returns both keys with a-key
// before z-key.
func (s *APIKeyRepoSuite) TestListByUserID_SortByNameAsc() {
	user := s.mustCreateUser("sort-name@example.com")
	s.mustCreateApiKey(user.ID, "sk-z", "z-key", nil)
	s.mustCreateApiKey(user.ID, "sk-a", "a-key", nil)

	keys, _, err := s.repo.ListByUserID(s.ctx, user.ID, pagination.PaginationParams{
		Page:      1,
		PageSize:  10,
		SortBy:    "name",
		SortOrder: "asc",
	}, apikey.APIKeyListFilters{})
	s.Require().NoError(err)
	s.Require().Len(keys, 2)
	s.Require().Equal("a-key", keys[0].Name)
	s.Require().Equal("z-key", keys[1].Name)
}

// TestListByUserID_SortByID creates two keys in increasing storage-ID order in
// the suite transaction. A descending ID request returns the second key before
// the first.
func (s *APIKeyRepoSuite) TestListByUserID_SortByID() {
	user := s.mustCreateUser("sort-id@example.com")
	first := s.mustCreateApiKey(user.ID, "sk-id-a", "a-key", nil)
	second := s.mustCreateApiKey(user.ID, "sk-id-b", "b-key", nil)

	keys, _, err := s.repo.ListByUserID(s.ctx, user.ID, pagination.PaginationParams{
		Page:      1,
		PageSize:  10,
		SortBy:    "id",
		SortOrder: "desc",
	}, apikey.APIKeyListFilters{})
	s.Require().NoError(err)
	s.Require().Len(keys, 2)
	s.Require().Equal(second.ID, keys[0].ID)
	s.Require().Equal(first.ID, keys[1].ID)
}

// TestListByUserID_SortByUsagePaginatesInSQL inserts zero-usage and equal-usage
// keys in PostgreSQL and verifies SQL-paged usage sorting, matching-direction
// ID tie-breaking, total counts, and out-of-range empty pages.
func (s *APIKeyRepoSuite) TestListByUserID_SortByUsagePaginatesInSQL() {
	user := s.mustCreateUser("sort-usage@example.com")
	provider, err := s.client.Provider.Create().
		SetName("sort-usage-provider").
		SetPlatform(capability.PlatformOpenAI).
		SetType(capability.ProviderTypeAPIKey).
		SetStatus(billing.StatusActive).
		SetCredentials(map[string]any{"api_key": "sk-test"}).
		Save(s.ctx)
	s.Require().NoError(err)

	k1 := s.mustCreateApiKey(user.ID, "sk-usage-1", "k1", nil)
	k2 := s.mustCreateApiKey(user.ID, "sk-usage-2", "k2", nil)
	k3 := s.mustCreateApiKey(user.ID, "sk-usage-3", "k3", nil)
	k4 := s.mustCreateApiKey(user.ID, "sk-usage-4", "k4", nil)

	now := time.Now().UTC().Add(-time.Hour)
	for i, keyID := range []int64{k3.ID, k4.ID} {
		_, saveErr := s.client.UsageLog.Create().
			SetUserID(user.ID).
			SetAPIKeyID(keyID).
			SetProviderID(provider.ID).
			SetRequestID("req-sort-usage-" + string(rune('a'+i))).
			SetModel("gpt-5").
			SetActualCost(3.25).
			SetCreatedAt(now).
			Save(s.ctx)
		s.Require().NoError(saveErr)
	}

	descPage1, meta, err := s.repo.ListByUserID(s.ctx, user.ID, pagination.PaginationParams{
		Page:      1,
		PageSize:  2,
		SortBy:    "usage",
		SortOrder: "desc",
	}, apikey.APIKeyListFilters{})
	s.Require().NoError(err)
	s.Require().Equal(int64(4), meta.Total)
	s.Require().Equal([]int64{k4.ID, k3.ID}, []int64{descPage1[0].ID, descPage1[1].ID})

	descPage2, _, err := s.repo.ListByUserID(s.ctx, user.ID, pagination.PaginationParams{
		Page:      2,
		PageSize:  2,
		SortBy:    "usage",
		SortOrder: "desc",
	}, apikey.APIKeyListFilters{})
	s.Require().NoError(err)
	s.Require().Equal([]int64{k2.ID, k1.ID}, []int64{descPage2[0].ID, descPage2[1].ID})

	ascPage1, _, err := s.repo.ListByUserID(s.ctx, user.ID, pagination.PaginationParams{
		Page:      1,
		PageSize:  2,
		SortBy:    "usage",
		SortOrder: "asc",
	}, apikey.APIKeyListFilters{})
	s.Require().NoError(err)
	s.Require().Equal([]int64{k1.ID, k2.ID}, []int64{ascPage1[0].ID, ascPage1[1].ID})

	emptyPage, emptyMeta, err := s.repo.ListByUserID(s.ctx, user.ID, pagination.PaginationParams{
		Page:      3,
		PageSize:  2,
		SortBy:    "usage",
		SortOrder: "desc",
	}, apikey.APIKeyListFilters{})
	s.Require().NoError(err)
	s.Require().Equal(int64(4), emptyMeta.Total)
	s.Require().NotNil(emptyPage)
	s.Require().Empty(emptyPage)

	overflowPage, overflowMeta, err := s.repo.ListByUserID(s.ctx, user.ID, pagination.PaginationParams{
		Page:      math.MaxInt/2 + 2,
		PageSize:  2,
		SortBy:    "usage",
		SortOrder: "desc",
	}, apikey.APIKeyListFilters{})
	s.Require().NoError(err)
	s.Require().Equal(int64(4), overflowMeta.Total)
	s.Require().NotNil(overflowPage)
	s.Require().Empty(overflowPage)
}
