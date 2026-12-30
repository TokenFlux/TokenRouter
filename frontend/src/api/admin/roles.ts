import { apiClient } from '../client'
import type { AdminRole, RoleDirectory } from './roles.types'
import type { AdminAccess } from '../identity.types'

// roles.ts submits observed versions with role edits and complete membership replacements.

export async function getRoleDirectory() {
  return (await apiClient.get<RoleDirectory>('/admin/roles')).data
}

export async function saveRole(role: AdminRole) {
  const { name, description, permissions, version } = role
  const input = { name, description, permissions, version }
  if (role.id) return apiClient.put(`/admin/roles/${role.id}`, input)
  return apiClient.post('/admin/roles', input)
}

export async function deleteRole(role: AdminRole) {
  return apiClient.delete(`/admin/roles/${role.id}`, { params: { version: role.version } })
}

export async function getRoleAssignment(userID: number) {
  return (await apiClient.get<AdminAccess>(`/admin/users/${userID}/roles`)).data
}

export async function setRoleAssignment(userID: number, roleIDs: number[], version: number) {
  return apiClient.put(`/admin/users/${userID}/roles`, { role_ids: roleIDs, version })
}

export async function updateUserNotes(userID: number, notes: string) {
  return apiClient.put(`/admin/users/${userID}/notes`, { notes })
}
