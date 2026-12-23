<script setup lang="ts">
import { computed, ref, useId } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import DateTimePicker from '@/components/common/DateTimePicker.vue'
import { formatDateTimeLocalInput, parseDateTimeLocalInputToISO } from '../utils/opsDiagnosis'

// OpsTimeRangeDialog.vue edits one local-time interval for dashboard or log
// queries. Each opening receives a new draft and publishes only complete bounds.
const props = defineProps<{
  start?: string | null // Current ISO interval start.
  end?: string | null // Current ISO interval end.
}>()
const emit = defineEmits<{
  apply: [start: string, end: string] // Valid ISO bounds in chronological order.
  close: [] // Dismiss the editor without changing the active range.
}>()
const { t } = useI18n()
const id = useId()
const now = Date.now()
const start = ref(formatDateTimeLocalInput(new Date(props.start || now - 3600000)))
const end = ref(formatDateTimeLocalInput(new Date(props.end || now)))

// The API limits explicit windows to thirty elapsed days, including across DST.
const interval = computed(() => {
  const from = parseDateTimeLocalInputToISO(start.value)
  const to = parseDateTimeLocalInputToISO(end.value)
  if (!from || !to) return null
  const duration = Date.parse(to) - Date.parse(from)
  return duration > 0 && duration <= 30 * 86400000 ? { from, to } : null
})
</script>

<template>
  <BaseDialog
    show
    :title="t('admin.ops.customTimeRange.title')"
    width="narrow"
    @close="emit('close')"
  >
    <div class="space-y-4">
      <div>
        <label class="input-label" :for="id + '-start'">{{
          t('admin.ops.customTimeRange.startTime')
        }}</label>
        <DateTimePicker :id="id + '-start'" v-model="start" :clearable="false" />
      </div>
      <div>
        <label class="input-label" :for="id + '-end'">{{
          t('admin.ops.customTimeRange.endTime')
        }}</label>
        <DateTimePicker :id="id + '-end'" v-model="end" :min="start" :clearable="false" />
      </div>
      <p v-if="!interval" class="input-error-text" role="alert">{{
        t('admin.ops.customTimeRange.invalid')
      }}</p>
    </div>
    <template #footer>
      <div class="flex justify-end gap-2">
        <button type="button" class="btn btn-secondary" @click="emit('close')">{{
          t('common.cancel')
        }}</button>
        <button
          type="button"
          class="btn btn-primary"
          :disabled="!interval"
          @click="interval && emit('apply', interval.from, interval.to)"
          >{{ t('common.confirm') }}</button
        >
      </div>
    </template>
  </BaseDialog>
</template>
