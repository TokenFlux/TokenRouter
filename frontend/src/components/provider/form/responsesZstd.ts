import type { ResponsesZstdSettings } from '@/api/admin/providers.types'

// responsesZstd.ts shares the OpenAI Responses compression defaults and level
// choices between individual forms and independently applied bulk settings.

// readResponsesZstd creates a fresh draft, including for providers saved before
// compression settings existed.
export function readResponsesZstd(extra?: Partial<ResponsesZstdSettings>): ResponsesZstdSettings {
  return {
    openai_responses_zstd_enabled: extra?.openai_responses_zstd_enabled === true,
    openai_responses_zstd_min_bytes: extra?.openai_responses_zstd_min_bytes ?? 2_000_000,
    openai_responses_zstd_level: extra?.openai_responses_zstd_level ?? 1,
  }
}

// responsesZstdLevels presents distinct encoder presets rather than numeric aliases.
export function responsesZstdLevels(t: (key: string) => string) {
  return [
    { value: 1, label: t('admin.providers.openai.zstdFastest') },
    { value: 3, label: t('admin.providers.openai.zstdDefault') },
    { value: 6, label: t('admin.providers.openai.zstdBetter') },
    { value: 10, label: t('admin.providers.openai.zstdBest') },
  ]
}
