<script setup lang="ts">
import { onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import type { PluginInstallation } from '@/api/admin/plugins.types'
import type { PluginManifest } from '@/api/plugins.types'
import { setPluginPage } from '@/api/admin/plugins'
import { pluginText } from '@/components/plugin/configurationFields'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'
import SettingsNotice from '@/components/common/settings/SettingsNotice.vue'
import { isStepUpCancelled, useStepUp } from '@/composables/useStepUp'
import { useAppStore } from '@/stores/app'
import { pluginDefaultPath } from '../pluginPresentation'
import { pluginErrorMessage } from '../pluginErrors'

// PluginPagePaths.vue edits site-specific page locations at initial install or
// for an existing release. Each installed entry is saved independently.
const props = defineProps<{
  manifest: PluginManifest
  installation?: PluginInstallation
  readOnly?: boolean
}>()
const paths = defineModel<Record<string, string>>({ default: () => ({}) })
const emit = defineEmits<{ saved: [] }>()
const { t, locale } = useI18n()
const app = useAppStore()
const stepUp = useStepUp()
const keep = ref<Record<string, boolean>>({})
const saving = ref(false)
const error = ref('')
watch(
  () => JSON.stringify(props.installation?.page_locations),
  () => {
    if (!props.installation) return
    const locations = props.installation.page_locations ?? {}
    paths.value = Object.fromEntries(
      Object.entries(locations).map(([key, value]) => [key, value.path ?? '']),
    )
    keep.value = Object.fromEntries(
      Object.entries(locations).map(([key, value]) => [key, !!value.aliases?.length]),
    )
  },
  { immediate: true },
)

async function save(page: string) {
  const item = props.installation
  if (!item || props.readOnly || saving.value) return
  const path = paths.value[page]?.trim() ?? ''
  const keepRedirect = !!keep.value[page]
  saving.value = true
  error.value = ''
  try {
    await stepUp.run(() => setPluginPage(item.plugin_id, page, path, keepRedirect))
    emit('saved')
    app.showSuccess(t('admin.plugins.saved'))
  } catch (e) {
    if (!isStepUpCancelled(e)) error.value = pluginErrorMessage(e, t('admin.plugins.saveFailed'))
  } finally {
    saving.value = false
  }
}
onBeforeUnmount(() => stepUp.onCancel())
</script>
<template>
  <section v-if="manifest.frontend?.pages?.length" class="space-y-4">
    <SettingsNotice v-if="error" tone="error">{{ error }}</SettingsNotice>
    <p class="text-sm text-gray-500 dark:text-dark-400">{{ t('admin.plugins.paths.hint') }}</p>
    <div v-for="page in manifest.frontend.pages" :key="page.id" class="card space-y-3 p-4">
      <label class="block space-y-2">
        <span class="flex flex-wrap items-center justify-between gap-2 text-sm font-medium"
          ><span>{{ pluginText(page.title, locale, page.id) }}</span>
          <span class="text-xs text-gray-500 dark:text-dark-400"
            >{{ t('admin.plugins.paths.' + (page.document ? 'standalone' : 'embedded')) }} ·
            {{ t('admin.plugins.paths.' + page.audience) }}</span
          ></span
        >
        <input
          v-model.trim="paths[page.id]"
          class="input w-full font-mono"
          :placeholder="pluginDefaultPath(manifest.id, page)"
          :aria-label="t('admin.plugins.paths.custom') + ' ' + page.id"
          :disabled="saving || readOnly"
          maxlength="192"
        />
      </label>
      <template v-if="installation">
        <p
          v-if="installation.page_locations?.[page.id]?.aliases?.length"
          class="break-words text-xs"
          >{{ t('admin.plugins.paths.aliases') }} ·
          {{ installation.page_locations[page.id]?.aliases?.join(', ') }}</p
        >
        <div class="flex flex-wrap items-center justify-between gap-3"
          ><label class="inline-flex items-center gap-2 text-sm"
            ><input v-model="keep[page.id]" type="checkbox" :disabled="saving || readOnly" />{{
              t('admin.plugins.paths.redirect')
            }}</label
          >
          <button
            type="button"
            class="btn btn-primary"
            :disabled="saving || readOnly"
            @click="save(page.id)"
            >{{ t('admin.plugins.paths.save') }}</button
          ></div
        ></template
      >
    </div>
    <TotpStepUpDialog v-if="installation" :controller="stepUp" />
  </section>
</template>
