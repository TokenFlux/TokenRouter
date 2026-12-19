package main

import (
	"testing"

	"github.com/TokenFlux/TokenRouter/internal/identity"
)

// main_test.go verifies maintenance JWT recipient validation in cmd/jwtgen.

// TestValidateAdminUser accepts an active administrator and rejects nil,
// non-administrator, and inactive accounts.
func TestValidateAdminUser(t *testing.T) {
	cases := []struct {
		name    string
		user    *identity.User
		wantErr bool
	}{
		{name: "active admin", user: &identity.User{ID: 1, Email: "a@example.com", Role: identity.RoleAdmin, Status: identity.StatusActive}},
		{name: "nil user", user: nil, wantErr: true},
		{name: "regular user", user: &identity.User{ID: 2, Email: "u@example.com", Role: identity.RoleUser, Status: identity.StatusActive}, wantErr: true},
		{name: "disabled admin", user: &identity.User{ID: 3, Email: "d@example.com", Role: identity.RoleAdmin, Status: "disabled"}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateAdminUser(tc.user)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error for %s: %v", tc.name, err)
			}
		})
	}
}
