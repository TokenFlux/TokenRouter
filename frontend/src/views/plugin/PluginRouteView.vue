<script setup lang="ts">
import { useRoute } from 'vue-router'
import NotFoundView from '@/views/NotFoundView.vue'
import PluginPageView from './PluginPageView.vue'

// PluginRouteView.vue handles explicit plugin matches only after built-in routes have declined.
const route = useRoute()
</script>
<template>
  <PluginPageView v-if="route.meta.pluginEntry" />
  <NotFoundView v-else />
</template>
