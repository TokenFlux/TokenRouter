<template>
  <span class="badge ring-1 ring-inset" :class="roleColors[kind]">
    <slot />
  </span>
</template>

<script setup lang="ts">
import type { UserRole } from '@/api/identity.types'

// UserRoleBadge.vue shares account role colors and inset borders while callers
// supply the localized role label or the name of an assigned role.

type RoleKind = UserRole | 'custom'

defineProps<{
  kind: RoleKind // Built-in account role or a named administrative role.
}>()

const roleColors: Record<RoleKind, string> = {
  admin: 'badge-purple ring-purple-200 dark:ring-purple-400/30',
  user: 'badge-gray ring-black/10 dark:ring-dark-500',
  custom: 'badge-primary ring-primary-300 dark:ring-primary-400/30',
}
</script>
