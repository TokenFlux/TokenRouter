import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import type { SystemSettings, UpdateSettingsRequest } from '@/api/admin/settings.types'
import { useAppStore } from '@/stores/app'
import { sanitizeUrl } from '@/utils/url'

// siteFavicon.ts renders a square PNG in the administrator's browser and keeps
// a manual preview separate from published settings until the bulk write succeeds.

// The server checks the same dimensions before accepting a generated PNG.
const size = 192

// renderSiteFavicon draws the whole logo on a transparent canvas. Loading as
// an image keeps SVG markup out of the DOM and requires CORS for remote pixels.
export async function renderSiteFavicon(logo: string): Promise<string> {
  const src = sanitizeUrl(logo, { allowRelative: true, allowDataUrl: true })
  if (!src) throw new Error('Invalid logo URL')
  const image = new Image()
  image.crossOrigin = 'anonymous'
  image.src = src
  const timeout = window.setTimeout(() => {
    image.removeAttribute('src')
  }, 10000)
  try {
    await image.decode()
  } finally {
    window.clearTimeout(timeout)
  }
  const canvas = document.createElement('canvas')
  canvas.width = canvas.height = size
  const ctx = canvas.getContext('2d')
  if (!ctx || !image.naturalWidth || !image.naturalHeight) throw new Error('Cannot render logo')
  const scale = size / Math.max(image.naturalWidth, image.naturalHeight)
  const width = image.naturalWidth * scale
  const height = image.naturalHeight * scale
  ctx.imageSmoothingQuality = 'high'
  ctx.drawImage(image, (size - width) / 2, (size - height) / 2, width, height)
  const png = canvas.toDataURL('image/png')
  if (!png.startsWith('data:image/png;base64,')) throw new Error('Cannot encode favicon')
  return png
}

// useSiteFavicon remembers which logo already has a published icon. A new
// selection or a discarded edit invalidates even an unfinished manual render.
export function useSiteFavicon(form: Pick<SystemSettings, 'site_logo'>) {
  const app = useAppStore()
  const { t } = useI18n()
  const savedLogo = ref('')
  const ready = ref(false)
  const draft = ref('')
  const rendering = ref(false)
  let generation = 0

  // Only previously saved logos need an explicit way to reveal the save bar.
  const canGenerate = computed(
    () => !!form.site_logo && form.site_logo === savedLogo.value && !ready.value && !draft.value,
  )

  // Replacing the logo must not publish a PNG rendered for the previous draft.
  function discard() {
    generation++
    draft.value = ''
    rendering.value = false
  }
  watch(() => form.site_logo, discard, { flush: 'sync' })

  // Load and successful write responses establish the same baseline.
  function reset(settings: SystemSettings) {
    discard()
    savedLogo.value = settings.site_logo
    ready.value = !!settings.site_favicon_ready
  }

  // A manual action edits only the draft. The page owns saving and discarding it.
  async function generate() {
    if (!canGenerate.value || rendering.value) return
    const current = generation
    rendering.value = true
    try {
      const png = await renderSiteFavicon(form.site_logo)
      if (current === generation) draft.value = png
    } catch {
      if (current === generation) app.showWarning(t('admin.settings.site.faviconFailed'))
    } finally {
      if (current === generation) rendering.value = false
    }
  }

  // Generate once for the exact request snapshot, before any step-up retries.
  // Failure leaves the original logo usable and unrelated changes writable.
  async function prepare(payload: UpdateSettingsRequest) {
    const logo = payload.site_logo
    if (!logo || (ready.value && savedLogo.value === logo)) return
    try {
      payload.site_favicon = draft.value || (await renderSiteFavicon(logo))
    } catch {
      app.showWarning(t('admin.settings.site.faviconFailed'))
    }
  }
  return { draft, rendering, canGenerate, reset, generate, prepare, discard }
}
