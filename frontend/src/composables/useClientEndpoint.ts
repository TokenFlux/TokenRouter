import { computed, shallowRef, watch } from 'vue'
import type { APIEndpoint } from '@/api/settings.types'

// useClientEndpoint.ts keeps one selection per open client dialog. A refresh
// can change names and order without changing where the key is sent.

// EndpointList distinguishes pending settings, an unsuccessful read, and a
// complete list (including a confirmed empty list).
export type EndpointList = APIEndpoint[] | null | undefined

// useClientEndpoint resets each time the dialog opens or the credential changes.
// An updated or removed address invalidates the selection, even when only one
// destination remains. A fresh opening may again select a single address.
export function useClientEndpoint(credential: () => string | null, endpoints: () => EndpointList) {
  // Undefined permits automatic initial selection. Null requires user input.
  const choice = shallowRef<Pick<APIEndpoint, 'id' | 'endpoint'> | null>()
  const find = (id: string) => {
    const rows = endpoints()
    if (!rows) return
    if (rows.length === 0 && id === '') return { id, endpoint: window.location.origin }
    return rows.find((item) => item.id === id)
  }
  watch(
    [credential, endpoints],
    ([key, rows], [previous]) => {
      if (!key || key !== previous) choice.value = undefined
      if (!key || !rows) return
      if (choice.value === undefined) {
        choice.value = rows.length > 1 ? null : find(rows[0]?.id ?? '')
      } else if (choice.value && find(choice.value.id)?.endpoint !== choice.value.endpoint) {
        choice.value = null
      }
    },
    { immediate: true },
  )

  const selectedId = computed({
    get: () => choice.value?.id ?? null,
    set: (id: string | null) => {
      choice.value = id === null ? null : (find(id) ?? null)
    },
  })
  const baseUrl = computed(() => {
    const current = choice.value
    if (!credential() || !current || find(current.id)?.endpoint !== current.endpoint) return null
    return current.endpoint
  })
  return { selectedId, baseUrl }
}
