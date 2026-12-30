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
      <div class="space-y-2">
        <h3 class="font-medium text-ink">{{ t('admin.roles.custom') }}</h3>
        <p v-if="!directory.roles.length" class="text-sm text-gray-500">{{
          t('admin.roles.empty')
        }}</p>
        <label
          v-for="role in directory.roles"
          :key="role.id"
          class="flex cursor-pointer items-start gap-3 rounded-control border p-3"
          :class="
            selected.includes(role.id)
              ? 'border-primary-400 bg-primary-50 dark:bg-primary-900/20'
              : 'border-gray-200 dark:border-dark-700'
          "
        >
          <input v-model="selected" type="checkbox" :value="role.id" class="mt-1" />
          <span class="min-w-0 break-words text-sm text-ink">
            <span class="block font-medium">{{ role.name }}</span>
            <span class="text-gray-500 dark:text-dark-400">{{
              role.description || t('admin.roles.count', { n: role.permissions.length })
            }}</span>
          </span>
        </label>
      </div>
      <div class="min-w-0 space-y-2">
        <h3 class="font-medium text-ink">{{ t('admin.roles.effective', { n: sources.size }) }}</h3>
        <p v-if="!sources.size" class="text-sm text-gray-500 dark:text-dark-400">{{
          t('admin.roles.none')
        }}</p>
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
          v-if="removed.length"
          class="rounded-control bg-amber-50 p-3 text-sm text-amber-800 dark:bg-amber-900/20 dark:text-amber-300"
        >
          <p class="font-medium">{{ t('admin.roles.loss', { n: removed.length }) }}</p>
          <p class="mt-1 break-words">{{ removed.map(label).join(' · ') }}</p>
          <p v-if="assignment.permissions.includes('mcp.use')" class="mt-2">{{
            t(removed.includes('mcp.use') ? 'admin.roles.revokeAll' : 'admin.roles.revoke')
          }}</p>
        </div>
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
import { useAppStore } from '@/stores/app'
import { getRoleDirectory, getRoleAssignment, setRoleAssignment } from '@/api/admin/roles'
import type { RoleDirectory } from '@/api/admin/roles.types'
import type { AdminAccess } from '@/api/identity.types'
import type { AdminUser } from '@/api/admin/users.types'

// UserRolesDialog.vue previews the union of selected roles and the precise
// permissions lost when removing a membership. Only confirmed changes are submitted.

const props = defineProps<{ user: AdminUser }>()
const emit = defineEmits<{ close: [] }>()
const { t, locale } = useI18n()
const app = useAppStore()
const stepUp = useStepUp()
const loading = ref(true)
const saving = ref(false)
const conflict = ref(false)
const error = ref('')
const directory = ref<RoleDirectory>()
const assignment = ref<AdminAccess>()
const selected = ref<number[]>([])
const sources = computed(() => {
  const result = new Map<string, string[]>()
  for (const role of directory.value?.roles ?? []) {
    if (!selected.value.includes(role.id)) continue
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
