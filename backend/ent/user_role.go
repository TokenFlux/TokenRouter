package ent

import "github.com/TokenFlux/TokenRouter/internal/identity"

// user_role.go reads the compatibility projection selected by the User schema.
// Newly constructed entities have no authority until read from storage.

// AccountRole returns the built-in identity for legacy DTOs and authorization.
func (u *User) AccountRole() string {
	role, _ := u.Value("account_role")
	if role == identity.RoleAdmin {
		return identity.RoleAdmin
	}
	return identity.RoleUser
}
