<template>
  <div class="flex flex-col gap-2 lg:flex-row lg:items-start lg:justify-between">
    <div class="flex min-w-0 flex-1 items-center gap-2">
      <SearchInput
        v-model="search"
        :aria-label="placeholder"
        :placeholder="placeholder"
        class="min-w-0 flex-1 sm:w-56 sm:flex-none lg:w-48 xl:w-64"
        @search="emit('search')"
      />
      <FilterDropdown :active-count="activeFilterCount" keep-mounted @reset="emit('reset')">
        <slot name="filters" />
      </FilterDropdown>
    </div>
    <div class="flex shrink-0 justify-end gap-2">
      <button
        type="button"
        class="btn btn-secondary shrink-0 btn-icon"
        :disabled="loading"
        :title="t('common.refresh')"
        :aria-label="t('common.refresh')"
        @click="emit('refresh')"
      >
        <Icon name="refresh" size="sm" :class="loading ? 'animate-spin' : ''" />
      </button>
      <slot name="actions" />
      <button
        v-if="createLabel"
        type="button"
        class="btn btn-primary whitespace-nowrap"
        :data-tour="createTour"
        :disabled="createDisabled"
        @click="emit('create')"
      >
        <Icon name="plus" size="sm" class="sm:mr-2" />
        {{ createLabel }}
      </button>
    </div>
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import FilterDropdown from '@/components/common/FilterDropdown.vue'
import SearchInput from '@/components/common/SearchInput.vue'
import Icon from '@/components/icons/Icon.vue'

// CredentialListToolbar.vue keeps API key and MCP list controls in the same responsive
// groups. Each page supplies its own filters, configuration and scope controls, and
// omits the creation label when credentials can only be issued outside the console.
defineProps<{
  placeholder: string // Localized search hint for the selected list.
  activeFilterCount: number // Applied conditions excluding the search query.
  loading: boolean // Prevents a second refresh while the current list loads.
  createLabel?: string // Visible creation action for this scope.
  createDisabled?: boolean // Creation prerequisites are still loading.
  createTour?: string // Optional onboarding target for the creation button.
}>()

// Local filters consume each edit. Server-backed lists can wait for the debounced event.
const search = defineModel<string>({ required: true })
const emit = defineEmits<{
  search: [] // Debounced search request.
  reset: [] // Clear the page's filter conditions.
  refresh: [] // Reload the current list.
  create: [] // Open the page's creation flow.
}>()
const { t } = useI18n()
</script>
