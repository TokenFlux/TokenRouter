// roles.types.ts describes the role editor's mounted catalogue and revisioned definitions.

export interface RolePermission {
  id: string
  module: string
  title: string
  title_zh: string
  sensitive: boolean
  protected?: boolean
  requires?: string
}

export interface AdminRole {
  id: number
  name: string
  description: string
  members: number
  version: number
  permissions: string[]
}

export interface RoleDirectory {
  roles: AdminRole[]
  permissions: RolePermission[]
  templates: Record<string, string[]>
}
