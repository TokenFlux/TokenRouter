<template>
  <AppLayout>
    <section class="card p-5">
      <h2 class="font-medium text-ink">{{ t('admin.roles.myAccess') }}</h2>
      <p class="mt-2 text-sm text-gray-500 dark:text-dark-400">{{ t('admin.roles.noPage') }}</p>
      <ul class="mt-4 flex flex-wrap gap-2">
        <li
          v-for="id in auth.user?.admin_access?.permissions"
          :key="id"
          class="rounded-control bg-surface-hover px-2 py-1 font-mono text-xs text-ink"
          >{{ id }}</li
        >
      </ul>
    </section>
  </AppLayout>
</template>
<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { useAuthStore } from '@/stores/auth'
import AppLayout from '@/components/layout/AppLayout.vue'

// AccessView.vue gives action-only roles a safe landing page without requesting dashboard data.
const { t } = useI18n()
const auth = useAuthStore()
</script>
