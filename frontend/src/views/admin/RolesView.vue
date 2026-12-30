<template>
  <AppLayout>
    <div class="space-y-5">
      <div v-if="error" class="card flex items-center justify-between p-4" role="alert">
        <span class="text-red-600 dark:text-red-400">{{ error }}</span>
        <button type="button" class="btn btn-secondary" @click="load">{{
          t('common.retry')
        }}</button>
      </div>
      <section>
        <div class="mb-3 flex items-center justify-between gap-2">
          <h2 class="text-base font-semibold text-ink">{{ t('admin.roles.templates') }}</h2>
          <button class="btn btn-primary" :disabled="loading || !directory" @click="create()">
            <Icon name="plus" size="sm" class="mr-2" />{{ t('admin.roles.new') }}
          </button>
        </div>
        <div class="grid grid-cols-1 gap-3 sm:grid-cols-2 xl:grid-cols-5">
          <button
            v-for="(ids, key) in directory?.templates"
            :key="key"
            class="card text-link-area flex flex-col items-start gap-2 p-4 text-left transition-colors duration-fast hover:bg-surface-hover focus-visible:ring-2 focus-visible:ring-primary-500"
            @click="create(String(key), ids)"
          >
            <span class="flex w-full items-center justify-between gap-3">
              <span
                class="rounded-control p-2"
                :class="templateIcons[key]?.tone ?? 'bg-surface-badge text-ink'"
              >
                <Icon :name="templateIcons[key]?.name ?? 'shieldCheck'" size="md" />
              </span>
              <span class="text-xs text-gray-500 dark:text-dark-400">{{
                t('admin.roles.count', { n: ids.length })
              }}</span>
            </span>
            <span class="font-medium text-ink">{{ t('admin.roles.names.' + key) }}</span>
            <span class="flex-1 text-sm leading-relaxed text-gray-500 dark:text-dark-400">{{
              t('admin.roles.hints.' + key)
            }}</span>
            <span class="mt-1 text-sm text-link">{{ t('admin.roles.use') }}</span>
          </button>
        </div>
      </section>
      <section v-if="builtins.length">
        <h2 class="mb-3 text-base font-semibold text-ink">{{ t('admin.roles.builtin') }}</h2>
        <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <div v-for="role in builtins" :key="role.id" class="card flex items-start gap-3 p-4">
            <span
              class="rounded-control p-2"
              :class="
                role.builtin === 'admin'
                  ? 'bg-violet-100 text-violet-700 dark:bg-violet-400/10 dark:text-violet-300'
                  : 'bg-sky-100 text-sky-700 dark:bg-sky-400/10 dark:text-sky-300'
              "
            >
              <Icon :name="role.builtin === 'admin' ? 'shieldCheck' : 'user'" size="md" />
            </span>
            <div class="min-w-0 flex-1">
              <div class="flex items-center justify-between gap-2">
                <h3 class="font-medium text-ink">{{ t('admin.users.roles.' + role.builtin) }}</h3>
                <span class="text-xs text-ink-secondary">{{
                  t(role.builtin === 'user' ? 'admin.roles.allAccounts' : 'admin.roles.members', {
                    n: role.members,
                  })
                }}</span>
              </div>
              <p class="mt-1 text-sm text-ink-secondary">{{
                t('admin.roles.builtinHint.' + role.builtin)
              }}</p>
            </div>
          </div>
        </div>
      </section>
      <section>
        <div class="mb-3 flex flex-wrap items-center justify-between gap-3">
          <h2 class="text-base font-semibold text-ink">{{ t('admin.roles.custom') }}</h2>
          <input
            v-model="roleQuery"
            type="search"
            class="input sm:max-w-64"
            :placeholder="t('admin.roles.findRole')"
            :aria-label="t('admin.roles.findRole')"
          />
        </div>
        <div class="card divide-y divide-gray-100 dark:divide-dark-700">
          <div
            v-if="loading"
            :aria-label="t('common.loading')"
            aria-busy="true"
            class="space-y-4 p-4"
          >
            <Skeleton v-for="n in 3" :key="n" :height="32" />
          </div>
          <EmptyState
            v-else-if="!roles.length && !error"
            compact
            :title="t(roleQuery ? 'admin.roles.noMatch' : 'admin.roles.empty')"
          />
          <div v-for="role in roles" :key="role.id" class="flex flex-wrap items-center gap-3 p-4">
            <div class="min-w-0 flex-1">
              <h3 class="break-words font-medium text-ink">{{ role.name }}</h3>
              <p
                v-if="role.description"
                class="mt-1 break-words text-sm text-gray-500 dark:text-dark-400"
                >{{ role.description }}</p
              >
            </div>
            <div class="flex flex-wrap items-center gap-2 whitespace-nowrap">
              <span class="badge badge-gray">{{
                t('admin.roles.members', { n: role.members })
              }}</span>
              <span class="badge badge-gray">{{
                t('admin.roles.count', { n: role.permissions.length })
              }}</span>
            </div>
            <div class="flex items-center gap-1">
              <button
                type="button"
                class="flex flex-col items-center gap-0.5 rounded-control p-1.5 text-gray-500 transition-colors hover:bg-surface-hover hover:text-gray-900 dark:hover:text-white"
                @click="edit(role)"
              >
                <Icon name="edit" size="sm" />
                <span class="text-xs">{{ t('common.edit') }}</span>
              </button>
              <button
                type="button"
                class="flex flex-col items-center gap-0.5 rounded-control p-1.5 text-gray-500 transition-colors enabled:hover:bg-red-50 enabled:hover:text-red-600 disabled:cursor-not-allowed disabled:opacity-50 dark:enabled:hover:bg-red-900/20 dark:enabled:hover:text-red-400"
                :disabled="!!role.members"
                :title="role.members ? t('admin.roles.inUse') : t('common.delete')"
                @click="deleting = role"
              >
                <Icon name="trash" size="sm" :animate-on-hover="!role.members" />
                <span class="text-xs">{{ t('common.delete') }}</span>
              </button>
            </div>
          </div>
        </div>
      </section>
    </div>
    <BaseDialog
      :show="!!draft"
      :title="t(draft?.id ? 'admin.roles.edit' : 'admin.roles.new')"
      width="wide"
      @close="close"
    >
      <div v-if="draft" class="space-y-4">
        <div class="grid gap-3 sm:grid-cols-2">
          <label class="block text-sm font-medium text-ink"
            >{{ t('admin.roles.name')
            }}<input v-model.trim="draft.name" maxlength="80" class="input mt-1"
          /></label>
          <label class="block text-sm font-medium text-ink"
            >{{ t('admin.roles.note')
            }}<input v-model="draft.description" maxlength="500" class="input mt-1"
          /></label>
        </div>
        <div class="flex flex-wrap items-center gap-3">
          <input
            v-model="query"
            type="search"
            class="input min-w-0 flex-1"
            :aria-label="t('admin.roles.search')"
            :placeholder="t('admin.roles.search')"
          />
          <label class="flex items-center gap-2 text-sm text-ink"
            ><input v-model="selectedOnly" type="checkbox" />{{
              t('admin.roles.selected', { n: draft.permissions.length })
            }}</label
          >
        </div>
        <div class="space-y-2">
          <details
            v-for="[group, items] in groups"
            :key="group"
            class="rounded-control border border-gray-200 dark:border-dark-700"
            :open="!!query || selectedOnly"
          >
            <summary class="cursor-pointer px-3 py-2 text-sm font-medium text-ink">
              {{ groupTitle(group)
              }}<span class="float-right text-xs tabular-nums text-gray-500 dark:text-dark-400"
                >{{ items.filter((item) => chosen.has(item.id)).length }} / {{ items.length }}</span
              >
            </summary>
            <div class="grid gap-1 p-2 sm:grid-cols-2">
              <label
                v-for="item in items"
                :key="item.id"
                class="flex min-w-0 items-start gap-2 rounded-control p-2 text-sm hover:bg-surface-hover"
                :class="item.protected ? 'opacity-60' : 'cursor-pointer'"
              >
                <input
                  v-model="draft.permissions"
                  type="checkbox"
                  :value="item.id"
                  :disabled="item.protected"
                  class="mt-1 shrink-0"
                />
                <span class="min-w-0 break-words text-ink">
                  {{ label(item) }}
                  <span
                    v-if="item.protected"
                    class="ml-1 text-xs text-gray-500 dark:text-dark-400"
                    >{{ t('admin.roles.super') }}</span
                  >
                  <span
                    v-else-if="item.sensitive || group === 'data'"
                    class="ml-1 text-xs text-amber-700 dark:text-amber-400"
                    >{{ t('admin.roles.sensitive') }}</span
                  >
                  <span
                    v-if="item.requires"
                    class="block text-xs text-gray-500 dark:text-dark-400"
                    >{{ t('admin.roles.requires', { name: permissionName(item.requires) }) }}</span
                  >
                  <span
                    class="block break-all font-mono text-xs text-gray-500 dark:text-dark-400"
                    >{{ item.id }}</span
                  >
                </span>
              </label>
            </div>
          </details>
          <p v-if="!groups.length" class="text-sm text-gray-500">{{ t('admin.roles.noMatch') }}</p>
        </div>
      </div>
      <template #footer>
        <div class="min-w-0 flex-1 text-sm text-gray-500 dark:text-dark-400">
          <p v-if="draft?.members">{{
            t('admin.roles.impact', { n: draft.members, add: added, remove: removed })
          }}</p>
          <p v-if="removed" class="text-amber-700 dark:text-amber-400">{{
            t('admin.roles.revoke')
          }}</p>
          <p v-if="conflict" role="alert" class="text-red-600 dark:text-red-400">{{
            t('admin.roles.conflict')
          }}</p>
        </div>
        <button class="btn btn-secondary" @click="close">{{ t('common.cancel') }}</button>
        <button
          class="btn btn-primary"
          :disabled="!draft?.name || saving || conflict"
          @click="save"
          >{{ t('common.save') }}</button
        >
      </template>
    </BaseDialog>
    <ConfirmDialog
      :show="!!deleting"
      :title="t('common.delete')"
      :message="t('admin.roles.delete', { name: deleting?.name })"
      :danger="true"
      @confirm="remove"
      @cancel="deleting = null"
    />
    <TotpStepUpDialog :controller="stepUp" />
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import EmptyState from '@/components/common/EmptyState.vue'
import Skeleton from '@/components/common/Skeleton.vue'
import AppLayout from '@/components/layout/AppLayout.vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import Icon from '@/components/icons/Icon.vue'
import type { IconName } from '@/components/icons/registry'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'
import { useStepUp, isStepUpBlocked, isStepUpCancelled } from '@/composables/useStepUp'
import { useAppStore } from '@/stores/app'
import { getRoleDirectory, saveRole, deleteRole } from '@/api/admin/roles'
import type { AdminRole, RoleDirectory, RolePermission } from '@/api/admin/roles.types'

// RolesView.vue edits copied role definitions using the mounted operation catalogue.
// Selected IDs remain stable while searching and filtering, including across modules.

const { t, te, locale } = useI18n()
const app = useAppStore()
const stepUp = useStepUp()
const directory = ref<RoleDirectory>()
const loading = ref(false)
const error = ref('')
const saving = ref(false)
const conflict = ref(false)
const draft = ref<AdminRole | null>(null)
const deleting = ref<AdminRole | null>(null)
const roleQuery = ref('')
const query = ref('')
const selectedOnly = ref(false)
// Template colors follow the stable template keys, independent of list order and locale.
const templateIcons: Record<string, { name: IconName; tone: string }> = {
  support: {
    name: 'users',
    tone: 'bg-rose-50 text-rose-600 dark:bg-rose-500/15 dark:text-rose-400',
  },
  finance: {
    name: 'creditCard',
    tone: 'bg-emerald-50 text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-400',
  },
  operations: {
    name: 'server',
    tone: 'bg-sky-50 text-sky-700 dark:bg-sky-500/15 dark:text-sky-400',
  },
  marketing: {
    name: 'bell',
    tone: 'bg-amber-50 text-amber-700 dark:bg-amber-500/15 dark:text-amber-400',
  },
  observer: {
    name: 'chart',
    tone: 'bg-violet-50 text-violet-700 dark:bg-violet-500/15 dark:text-violet-400',
  },
}
const builtins = computed(() => directory.value?.roles.filter((role) => role.builtin) ?? [])
const roles = computed(() =>
  (directory.value?.roles ?? []).filter(
    (role) =>
      !role.builtin &&
      (role.name + ' ' + role.description).toLowerCase().includes(roleQuery.value.toLowerCase()),
  ),
)
const chosen = computed(() => new Set(draft.value?.permissions))
const original = computed(
  () => directory.value?.roles.find((r) => r.id === draft.value?.id)?.permissions ?? [],
)
const added = computed(
  () => draft.value?.permissions.filter((id) => !original.value.includes(id)).length ?? 0,
)
const removed = computed(() => original.value.filter((id) => !chosen.value.has(id)).length)
const groups = computed(() => {
  const map = new Map<string, RolePermission[]>()
  const search = query.value.trim().toLowerCase()
  for (const p of directory.value?.permissions ?? []) {
    if (selectedOnly.value && !chosen.value.has(p.id)) continue
    if (![p.id, p.title, p.title_zh, groupTitle(p.module)].join(' ').toLowerCase().includes(search))
      continue
    const items = map.get(p.module) ?? []
    items.push(p)
    map.set(p.module, items)
  }
  return Array.from(map)
})

// groupTitle shares module translations with the tool permission picker.
function groupTitle(group: string) {
  const key = 'admin.mcp.modules.' + group
  return group === 'data' ? t('admin.roles.data') : te(key) ? t(key) : group
}

function label(p: RolePermission) {
  return locale.value.startsWith('zh') && p.title_zh ? p.title_zh : p.title
}

function permissionName(id: string) {
  const item = directory.value?.permissions.find((p) => p.id === id)
  return item ? label(item) : id
}

async function load() {
  loading.value = true
  error.value = ''
  try {
    directory.value = await getRoleDirectory()
  } catch {
    error.value = t('admin.roles.failed')
  } finally {
    loading.value = false
  }
}

function create(key?: string, permissions: string[] = []) {
  edit({
    id: 0,
    version: 0,
    name: key ? t('admin.roles.names.' + key) : '',
    description: key ? t('admin.roles.hints.' + key) : '',
    permissions,
    members: 0,
  })
}

function edit(role: AdminRole) {
  draft.value = { ...role, permissions: [...role.permissions] }
  query.value = ''
  selectedOnly.value = false
  conflict.value = false
}

function close() {
  if (!saving.value) draft.value = null
}

async function mutate(action: () => Promise<unknown>) {
  if (saving.value) return
  saving.value = true
  try {
    await stepUp.run(action)
    app.showSuccess(t('common.success'))
    draft.value = null
    deleting.value = null
    await load()
  } catch (e) {
    if (isStepUpCancelled(e)) return
    if ((e as { status?: number }).status === 409) {
      conflict.value = true
      await load()
    }
    app.showError(
      isStepUpBlocked(e) ? t('stepUp.notEnabled') : (e as Error).message || t('admin.roles.failed'),
    )
  } finally {
    saving.value = false
  }
}

function save() {
  const current = draft.value
  if (!current || !current.name || conflict.value) return
  const snapshot = { ...current, permissions: [...current.permissions] }
  void mutate(() => saveRole(snapshot))
}

function remove() {
  const current = deleting.value
  if (current && !current.members) void mutate(() => deleteRole(current))
}

onMounted(load)
</script>
