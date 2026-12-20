import {
  inject,
  onBeforeUnmount,
  provide,
  ref,
  shallowRef,
  watch,
  type InjectionKey,
  type Ref,
  type ShallowRef,
} from 'vue'

// useScrollEdges.ts reports whether a scroll region hides content above or below its
// viewport, so BaseDialog and scrolling panels draw header and footer dividers only
// while they separate clipped content. Contained dialogs delegate scrolling to
// embedded content, which registers that inner region through useDialogScrollRegion.

// dialogScrollRegionKey carries the nearest dialog's registered inner scroll region.
const dialogScrollRegionKey: InjectionKey<ShallowRef<HTMLElement | null>> =
  Symbol('dialogScrollRegion')

// EDGE_TOLERANCE absorbs fractional scroll offsets from zoom and high-density displays,
// so a region resting at either end reports no hidden content.
const EDGE_TOLERANCE = 1

// provideDialogScrollRegion lets descendant content register the element that owns
// scrolling inside a contained dialog body; the returned ref holds the latest one.
export function provideDialogScrollRegion(): ShallowRef<HTMLElement | null> {
  const region = shallowRef<HTMLElement | null>(null)
  provide(dialogScrollRegionKey, region)
  return region
}

// useDialogScrollRegion registers element as the enclosing dialog's inner scroll
// region. Outside a dialog the call is a no-op, so shared components may always call it.
export function useDialogScrollRegion(element: Ref<HTMLElement | null>) {
  const region = inject(dialogScrollRegionKey, null)
  if (!region) return
  watch(
    element,
    (next) => {
      region.value = next
    },
    { immediate: true },
  )
  onBeforeUnmount(() => {
    if (region.value === element.value) region.value = null
  })
}

// useScrollEdges tracks content hidden beyond the top and bottom of the current
// region. Scrolling and size changes of the region or its direct children trigger
// measurement; children are re-observed when the region's child list changes.
export function useScrollEdges(region: () => HTMLElement | null) {
  const hiddenAbove = ref(false)
  const hiddenBelow = ref(false)

  watch(
    region,
    (element, _previous, onCleanup) => {
      hiddenAbove.value = false
      hiddenBelow.value = false
      if (!element) return

      const measure = () => {
        const remaining = element.scrollHeight - element.clientHeight - element.scrollTop
        hiddenAbove.value = element.scrollTop > EDGE_TOLERANCE
        hiddenBelow.value = remaining > EDGE_TOLERANCE
      }
      const resizeObserver =
        typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(measure)
      const observeChildren = () => {
        if (!resizeObserver) return
        resizeObserver.disconnect()
        resizeObserver.observe(element)
        for (const child of element.children) resizeObserver.observe(child)
      }
      const mutationObserver = new MutationObserver(() => {
        observeChildren()
        measure()
      })

      element.addEventListener('scroll', measure, { passive: true })
      mutationObserver.observe(element, { childList: true })
      observeChildren()
      measure()

      onCleanup(() => {
        element.removeEventListener('scroll', measure)
        mutationObserver.disconnect()
        resizeObserver?.disconnect()
      })
    },
    { immediate: true, flush: 'post' },
  )

  return { hiddenAbove, hiddenBelow }
}
