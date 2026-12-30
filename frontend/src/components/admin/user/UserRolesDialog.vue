<template>
  <BaseDialog
    :show="true"
    :title="t('admin.roles.assign')"
    :subtitle="user.email"
    width="wide"
    @close="close"
  >
    <p v-if="error" role="alert" class="mb-3 text-sm text-red-600 dark:text-red-400">{{ error }}</p>
    <p v-if="loading" class="text-sm text-ink">{{ t('common.loading') }}</p>
    <div v-else-if="assignment && directory" class="grid gap-4 sm:grid-cols-2">
      <div class="space-y-4">
        <section v-for="group in roleGroups" :key="group.label" class="space-y-2">
          <h3 class="font-medium text-ink">{{ group.label }}</h3>
          <p v-if="!group.roles.length" class="text-sm text-ink-secondary">{{
            t('admin.roles.empty')
          }}</p>
          <label
            v-for="role in group.roles"
            :key="role.id"
            class="flex items-start gap-3 rounded-control border p-3"
            :class="[
              role.builtin === 'user' || selected.includes(role.id)
                ? 'border-primary-400 bg-primary-50 dark:bg-primary-900/20'
                : 'border-gray-200 dark:border-dark-700',
              locked(role) ? 'cursor-default' : 'cursor-pointer',
            ]"
          >
            <input v-if="role.builtin === 'user'" type="checkbox" checked disabled class="mt-1" />
            <input
              v-else
              v-model="selected"
              type="checkbox"
              :value="role.id"
              :disabled="locked(role) || saving"
              class="mt-1"
            />
            <span class="min-w-0 break-words text-sm text-ink">
              <span class="block font-medium">{{
                role.builtin ? t('admin.users.roles.' + role.builtin) : role.name
              }}</span>
              <span class="text-ink-secondary">{{
                role.builtin
                  ? t('admin.roles.builtinHint.' + role.builtin)
                  : role.description || t('admin.roles.count', { n: role.permissions.length })
              }}</span>
              <span
                v-if="role.builtin === 'admin' && locked(role)"
                class="block text-xs text-ink-secondary"
                >{{ t('admin.roles.selfProtected') }}</span
              >
            </span>
          </label>
        </section>
      </div>
      <div class="min-w-0 space-y-2">
        <div
          v-if="fullAccess"
          class="rounded-control bg-violet-50 p-3 text-sm text-violet-800 dark:bg-violet-400/10 dark:text-violet-300"
        >
          <h3 class="font-medium">{{ t('admin.roles.fullAccess') }}</h3>
          <p class="mt-1">{{ t('admin.roles.keepRoles') }}</p>
        </div>
        <template v-else>
          <h3 class="font-medium text-ink">{{
            t('admin.roles.effective', { n: sources.size })
          }}</h3>
          <p
            v-if="assignment.super_admin"
            class="rounded-control bg-amber-50 p-3 text-sm text-amber-800 dark:bg-amber-900/20 dark:text-amber-300"
          >
            {{ t('admin.roles.demotion') }}
            {{ t(sources.has('mcp.use') ? 'admin.roles.revoke' : 'admin.roles.revokeAll') }}
          </p>
          <p v-if="!sources.size" class="text-sm text-ink-secondary">{{ t('admin.roles.none') }}</p>
          <div class="max-h-72 divide-y divide-gray-100 overflow-y-auto dark:divide-dark-700">
            <div
              v-for="[permission, names] in sources"
              :key="permission"
              class="flex items-center justify-between gap-3 py-2 text-sm text-ink"
            >
              <span class="min-w-0 break-words" :title="permission">{{ label(permission) }}</span>
              <span
                class="max-w-[50%] break-words text-right text-xs text-gray-500 dark:text-dark-400"
                >{{ names.join(' · ') }}</span
              >
            </div>
          </div>
          <div
            v-if="!assignment.super_admin && removed.length"
            class="rounded-control bg-amber-50 p-3 text-sm text-amber-800 dark:bg-amber-900/20 dark:text-amber-300"
          >
            <p class="font-medium">{{ t('admin.roles.loss', { n: removed.length }) }}</p>
            <p class="mt-1 break-words">{{ removed.map(label).join(' · ') }}</p>
            <p v-if="assignment.permissions.includes('mcp.use')" class="mt-2">{{
              t(removed.includes('mcp.use') ? 'admin.roles.revokeAll' : 'admin.roles.revoke')
            }}</p>
          </div>
        </template>
      </div>
    </div>
    <template #footer>
      <button class="btn btn-secondary" :disabled="saving" @click="close">{{
        t('common.cancel')
      }}</button>
      <button v-if="conflict" class="btn btn-secondary" @click="load">{{
        t('common.refresh')
      }}</button>
      <button
        v-else
        class="btn btn-primary"
        :disabled="!assignment || loading || saving"
        @click="save"
        >{{ t('common.save') }}</button
      >
    </template>
  </BaseDialog>
  <TotpStepUpDialog :controller="stepUp" />
</template>
<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'
import { useStepUp, isStepUpBlocked, isStepUpCancelled } from '@/composables/useStepUp'
import { useAuthStore } from '@/stores/auth'
import { useAppStore } from '@/stores/app'
import { getRoleDirectory, getRoleAssignment, setRoleAssignment } from '@/api/admin/roles'
import type { AdminRole, RoleDirectory } from '@/api/admin/roles.types'
import type { AdminAccess } from '@/api/identity.types'
import type { AdminUser } from '@/api/admin/users.types'

// UserRolesDialog.vue previews the union of selected roles and the precise
// permissions lost when removing a membership. Only confirmed changes are submitted.

const props = defineProps<{ user: AdminUser }>()
const emit = defineEmits<{ close: []; saved: [] }>()
const { t, locale } = useI18n()
const app = useAppStore()
const auth = useAuthStore()
const stepUp = useStepUp()
const loading = ref(true)
const saving = ref(false)
const conflict = ref(false)
const error = ref('')
const directory = ref<RoleDirectory>()
const assignment = ref<AdminAccess>()
const selected = ref<number[]>([])
const roleGroups = computed(() => {
  const roles = directory.value?.roles ?? []
  return [
    { label: t('admin.roles.builtin'), roles: roles.filter((role) => role.builtin) },
    { label: t('admin.roles.custom'), roles: roles.filter((role) => !role.builtin) },
  ]
})
function locked(role: AdminRole) {
  return role.builtin === 'user' || (role.builtin === 'admin' && props.user.id === auth.user?.id)
}
const fullAccess = computed(() =>
  directory.value?.roles.some(
    (role) => role.builtin === 'admin' && selected.value.includes(role.id),
  ),
)
const sources = computed(() => {
  const result = new Map<string, string[]>()
  for (const role of directory.value?.roles ?? []) {
    if (role.builtin || !selected.value.includes(role.id)) continue
    for (const id of role.permissions) result.set(id, [...(result.get(id) ?? []), role.name])
  }
  return result
})
const removed = computed(
  () => assignment.value?.permissions.filter((id) => !sources.value.has(id)) ?? [],
)

function label(id: string) {
  const p = directory.value?.permissions.find((option) => option.id === id)
  return p ? (locale.value.startsWith('zh') && p.title_zh ? p.title_zh : p.title) : id
}

function close() {
  if (!saving.value) emit('close')
}

async function load() {
  loading.value = true
  error.value = ''
  try {
    const [list, access] = await Promise.all([getRoleDirectory(), getRoleAssignment(props.user.id)])
    directory.value = list
    assignment.value = access
    selected.value = [...access.role_ids]
    conflict.value = false
  } catch {
    error.value = t('admin.roles.failed')
    conflict.value = true
  } finally {
    loading.value = false
  }
}

async function save() {
  if (!assignment.value || saving.value) return
  const ids = [...selected.value]
  const version = assignment.value.version
  saving.value = true
  try {
    await stepUp.run(() => setRoleAssignment(props.user.id, ids, version))
    app.showSuccess(t('common.success'))
    emit('saved')
    emit('close')
  } catch (e) {
    if (isStepUpCancelled(e)) return
    conflict.value = (e as { status?: number }).status === 409
    error.value = conflict.value
      ? t('admin.roles.conflict')
      : isStepUpBlocked(e)
        ? t('stepUp.notEnabled')
        : (e as Error).message || t('admin.roles.failed')
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>
