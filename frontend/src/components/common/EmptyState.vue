<template>
  <div class="empty-state" :class="{ 'empty-state-compact': compact }">
    <div class="empty-state-media">
      <slot name="icon">
        <component v-if="icon" :is="icon" class="empty-state-icon" aria-hidden="true" />
        <Icon v-else :name="iconName" size="lg" class="empty-state-icon" />
      </slot>
    </div>

    <h3 class="empty-state-title" :class="{ 'empty-state-title-strong': Boolean(description) }">
      {{ displayTitle }}
    </h3>

    <p v-if="description" class="empty-state-description">
      {{ description }}
    </p>

    <div v-if="actionText || $slots.action" class="mt-3">
      <slot name="action">
        <component
          :is="actionTo ? 'RouterLink' : 'button'"
          v-if="actionText"
          :to="actionTo"
          @click="!actionTo && $emit('action')"
          class="btn btn-primary"
        >
          <Icon v-if="actionIcon" name="plus" size="sm" />
          {{ actionText }}
        </component>
      </slot>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { Component } from 'vue'
import Icon from '@/components/icons/Icon.vue'
import type { IconName } from '@/components/icons/registry'

/**
 * EmptyState.vue renders a minimalist empty result message with a bare icon, title,
 * optional description, and optional action. Named slots replace the default icon or
 * action, title falls back through message to the translated empty label, and action
 * links use RouterLink while buttons emit an action event.
 */

/**
 * The i18n translator resolves this component's message keys using the current
 * application locale and its configured translation catalog.
 */
const { t } = useI18n()

/**
 * Props describes the caller supplied values consumed by EmptyState.
 */
interface Props {
  icon?: Component | string /* custom heading icon component */
  iconName?: IconName /* registered bare icon name */
  compact?: boolean /* reduced vertical padding flag */
  title?: string /* displayed heading text */
  description?: string /* optional explanatory text */
  actionText?: string /* default action label */
  actionTo?: string | object /* action navigation destination */
  actionIcon?: boolean /* action plus icon visibility */
  message?: string /* fallback heading text when title is omitted */
}

/**
 * props supplies empty state content, icon choice, density, and the default action;
 * named slots can replace the icon and action presentation.
 */
const props = withDefaults(defineProps<Props>(), {
  iconName: 'inbox',
  compact: false,
  description: '',
  actionIcon: true,
})

/**
 * displayTitle prefers a supplied title, falls back to message, and otherwise uses
 * the translated empty result heading.
 */
const displayTitle = computed(() => props.title || props.message || t('common.noData'))

/**
 * The action event asks the parent to handle the default button when no navigation
 * destination is configured.
 */
defineEmits(['action'])
</script>
