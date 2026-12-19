import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import type { BasePaginationResponse } from '@/api/common.types'
import type { Provider } from '@/api/admin/providers.types'
import { useProviderList } from '../useProviderList'

// useProviderList.spec.ts verifies pagination, debounced reloads, request
// cancellation, loading ownership, and error propagation in the provider list
// controller. Controlled list promises and fake timers isolate concurrent
// requests and component unmount cleanup from live HTTP transport.

// listProviders and listWithEtag capture outgoing pagination, filter, and
// cancellation arguments without hitting the administrator HTTP client.
const { listProviders, listWithEtag } = vi.hoisted(() => ({
  listProviders: vi.fn(),
  listWithEtag: vi.fn(),
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    providers: {
      list: listProviders,
      listWithEtag,
    },
  },
}))

// makeProvider builds a minimal active provider row for list response fixtures.
function makeProvider(id: number): Provider {
  return {
    id,
    name: `provider-${id}`,
    platform: 'openai',
    type: 'apikey',
    status: 'active',
    schedulable: true,
    concurrency: 1,
    priority: 1,
    created_at: '2026-10-01T00:00:00Z',
    updated_at: '2026-10-01T00:00:00Z',
  } as Provider
}

// deferred exposes manual settlement controls so tests can interleave
// overlapping requests and inspect intermediate loading state.
function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

// createController constructs useProviderList with spy callbacks so tests can
// distinguish full usage hydration from pagination statistics refreshes.
function createController(overrides?: {
  includeSchedulerScore?: () => boolean // Optional scheduler-column visibility stub.
  onLoaded?: () => Promise<void> // Optional full-load completion spy.
  refreshTodayStats?: () => Promise<void> // Optional background statistics spy.
}) {
  const clearSelection = vi.fn()
  const onLoaded = overrides?.onLoaded ?? vi.fn().mockResolvedValue(undefined)
  const refreshTodayStats = overrides?.refreshTodayStats ?? vi.fn().mockResolvedValue(undefined)
  const onRowMissing = vi.fn()
  const onRowReplaced = vi.fn()
  const isRefreshPaused = vi.fn(() => false)
  const includeSchedulerScore = overrides?.includeSchedulerScore ?? vi.fn(() => false)

  const controller = useProviderList({
    includeSchedulerScore,
    clearSelection,
    onLoaded,
    refreshTodayStats,
    onRowMissing,
    onRowReplaced,
    isRefreshPaused,
  })

  return {
    ...controller,
    spies: {
      clearSelection,
      onLoaded,
      refreshTodayStats,
      onRowMissing,
      onRowReplaced,
      isRefreshPaused,
      includeSchedulerScore,
    },
  }
}

describe('useProviderList', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.clearAllMocks()
    localStorage.clear()
    delete window.__APP_CONFIG__
    vi.spyOn(console, 'error').mockImplementation(() => {})
    listProviders.mockResolvedValue({
      items: [],
      total: 0,
      page: 1,
      page_size: 20,
      pages: 1,
    })
    listWithEtag.mockResolvedValue({
      notModified: true,
      etag: null,
      data: null,
    })
  })

  afterEach(() => {
    delete window.__APP_CONFIG__
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  // Initial loading begins with empty state, requests lightweight rows with the
  // default twenty-row page size, and omits lite on the subsequent load.
  // Completion must publish rows, release table loading before onLoaded runs,
  // and pass an AbortSignal to the API.
  it('loads rows with initial lite mode, default page size 20, and clears loading before onLoaded', async () => {
    const rows = [makeProvider(1), makeProvider(2)]
    listProviders.mockResolvedValue({
      items: rows,
      total: 2,
      page: 1,
      page_size: 20,
      pages: 1,
    })
    let loadingDuringCallback = true
    const onLoaded = vi.fn(async () => {
      loadingDuringCallback = controller.loading.value
    })
    const controller = createController({ onLoaded })

    expect(controller.providers.value).toHaveLength(0)
    expect(controller.pagination.page_size).toBe(20)

    await controller.load()

    expect(controller.providers.value).toEqual(rows)
    expect(controller.pagination.total).toBe(2)
    expect(controller.pagination.pages).toBe(1)
    expect(controller.loading.value).toBe(false)
    expect(loadingDuringCallback).toBe(false)
    expect(onLoaded).toHaveBeenCalledTimes(1)
    expect(listProviders).toHaveBeenNthCalledWith(
      1,
      1,
      20,
      expect.objectContaining({
        lite: '1',
        include_scheduler_score: '0',
        sort_by: 'name',
        sort_order: 'asc',
      }),
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    )

    await controller.load()
    expect(listProviders.mock.calls[1]?.[2]).not.toHaveProperty('lite')
  })

  // Injected runtime table configuration overrides the built-in twenty-row page
  // size before useProviderList initializes its reactive pagination state.
  // The first request must forward that configured fifty-row size to the API.
  it('initializes pagination from configured runtime table page size', async () => {
    window.__APP_CONFIG__ = {
      table_default_page_size: 50,
      table_page_size_options: [20, 50, 100],
    } as Window['__APP_CONFIG__']
    const controller = createController()

    await controller.load()

    expect(controller.pagination.page_size).toBe(50)
    expect(listProviders).toHaveBeenCalledWith(1, 50, expect.anything(), expect.anything())
  })

  // A list request remains unresolved after load starts and later settles with
  // an empty page. The loading flag must stay true throughout transport flight
  // and clear once the response resolves.
  it('keeps loading true while the list request is in flight', async () => {
    const pending = deferred<BasePaginationResponse<Provider>>()
    listProviders.mockReturnValueOnce(pending.promise)
    const controller = createController()

    const request = controller.load()
    expect(controller.loading.value).toBe(true)

    pending.resolve({ items: [], total: 0, page: 1, page_size: 20, pages: 0 })
    await request

    expect(controller.loading.value).toBe(false)
  })

  // After an initial five-page response, navigating to page three and then out
  // of bounds exercises pagination state and boundary clamping. Requests must
  // fetch the clamped page and trigger refreshTodayStats on completion.
  it('updates and clamps page numbers in handlePageChange and refreshes daily stats', async () => {
    listProviders.mockResolvedValue({
      items: [makeProvider(1)],
      total: 100,
      page: 1,
      page_size: 20,
      pages: 5,
    })
    const controller = createController()
    await controller.load()
    listProviders.mockClear()
    controller.spies.onLoaded.mockClear()

    controller.handlePageChange(3)
    expect(controller.pagination.page).toBe(3)
    await flushPromises()
    expect(listProviders).toHaveBeenCalledWith(3, 20, expect.anything(), expect.anything())
    expect(controller.spies.refreshTodayStats).toHaveBeenCalledTimes(1)
    expect(controller.spies.onLoaded).not.toHaveBeenCalled()

    controller.handlePageChange(999)
    expect(controller.pagination.page).toBe(5)
    await flushPromises()

    controller.handlePageChange(0)
    expect(controller.pagination.page).toBe(1)
    await flushPromises()
  })

  // Changing the page size while viewing page three invalidates the current
  // offset. The handler must reset pagination to page one, apply the new size,
  // and refresh daily statistics once the replacement rows arrive.
  it('resets pagination to page 1 on handlePageSizeChange and reloads with the new size', async () => {
    listProviders.mockResolvedValue({
      items: [makeProvider(1)],
      total: 100,
      page: 1,
      page_size: 20,
      pages: 5,
    })
    const controller = createController()
    await controller.load()
    controller.pagination.page = 3
    listProviders.mockClear()

    controller.handlePageSizeChange(50)
    expect(controller.pagination.page).toBe(1)
    expect(controller.pagination.page_size).toBe(50)

    await flushPromises()
    expect(listProviders).toHaveBeenCalledWith(1, 50, expect.anything(), expect.anything())
    expect(controller.spies.refreshTodayStats).toHaveBeenCalledTimes(1)
  })

  // Three filter edits trigger debouncedReload within the 300ms search window
  // while the user is on page three. Selection must clear synchronously on each
  // call, and advancing 300ms must dispatch exactly one first-page request.
  it('coalesces debouncedReload calls within 300ms and resets to page 1', async () => {
    const controller = createController()
    controller.pagination.page = 3

    controller.debouncedReload()
    controller.debouncedReload()
    controller.debouncedReload()

    expect(controller.spies.clearSelection).toHaveBeenCalledTimes(3)
    expect(listProviders).not.toHaveBeenCalled()

    await vi.advanceTimersByTimeAsync(300)
    await flushPromises()

    expect(controller.pagination.page).toBe(1)
    expect(listProviders).toHaveBeenCalledTimes(1)
    expect(listProviders).toHaveBeenCalledWith(1, 20, expect.anything(), expect.anything())
    expect(controller.spies.refreshTodayStats).toHaveBeenCalledTimes(1)
  })

  // Manual reload and column sorting both move a table away from an interior
  // page back to page one. Both operations must request page one and run full
  // onLoaded hydration when their responses complete.
  it('resets pagination to page 1 on reload and handleSort', async () => {
    listProviders.mockResolvedValue({
      items: [makeProvider(1)],
      total: 60,
      page: 1,
      page_size: 20,
      pages: 3,
    })
    const controller = createController()
    await controller.load()
    controller.pagination.page = 3
    listProviders.mockClear()
    controller.spies.onLoaded.mockClear()

    await controller.reload()
    expect(controller.pagination.page).toBe(1)
    expect(listProviders).toHaveBeenCalledWith(1, 20, expect.anything(), expect.anything())
    expect(controller.spies.onLoaded).toHaveBeenCalledTimes(1)

    controller.pagination.page = 2
    controller.handleSort('priority', 'desc')
    await flushPromises()

    expect(controller.pagination.page).toBe(1)
    expect(controller.sortState).toEqual({ sort_by: 'priority', sort_order: 'desc' })
    expect(listProviders).toHaveBeenLastCalledWith(
      1,
      20,
      expect.objectContaining({ sort_by: 'priority', sort_order: 'desc' }),
      expect.anything(),
    )
    expect(controller.spies.onLoaded).toHaveBeenCalledTimes(2)
  })

  // Starting a second load while the first transport request is still pending
  // aborts the first AbortSignal. When the aborted first request rejects, its
  // finally block must keep loading true until the second request completes.
  it('aborts the superseded request and preserves loading until the replacement load finishes', async () => {
    const signals: AbortSignal[] = []
    const second = deferred<BasePaginationResponse<Provider>>()
    let callIndex = 0
    listProviders.mockImplementation(
      (_page: number, _size: number, _params: unknown, options?: { signal?: AbortSignal }) => {
        callIndex += 1
        if (options?.signal) signals.push(options.signal)
        if (callIndex === 1) {
          return new Promise<BasePaginationResponse<Provider>>((_resolve, reject) => {
            options?.signal?.addEventListener('abort', () => {
              reject({ name: 'CanceledError', code: 'ERR_CANCELED' })
            })
          })
        }
        return second.promise
      },
    )

    const controller = createController()
    const firstLoad = controller.load()
    expect(controller.loading.value).toBe(true)

    const secondLoad = controller.load()
    expect(signals[0]?.aborted).toBe(true)
    expect(signals[1]?.aborted).toBe(false)

    await firstLoad
    expect(controller.loading.value).toBe(true)
    expect(controller.spies.onLoaded).not.toHaveBeenCalled()

    const secondRows = [makeProvider(2)]
    second.resolve({ items: secondRows, total: 1, page: 1, page_size: 20, pages: 1 })
    await secondLoad

    expect(controller.loading.value).toBe(false)
    expect(controller.providers.value).toEqual(secondRows)
    expect(controller.spies.onLoaded).toHaveBeenCalledTimes(1)
  })

  // A transport mock that ignores AbortSignal can still resolve after a newer
  // request has replaced its controller. Controller identity must discard the
  // stale payload and keep loading active for the newer request.
  it('discards stale responses from transports that resolve after being aborted', async () => {
    const first = deferred<BasePaginationResponse<Provider>>()
    const second = deferred<BasePaginationResponse<Provider>>()
    listProviders.mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise)

    const controller = createController()
    const firstLoad = controller.load()
    const secondLoad = controller.load()

    first.resolve({ items: [makeProvider(1)], total: 1, page: 1, page_size: 20, pages: 1 })
    await firstLoad

    expect(controller.providers.value).toEqual([])
    expect(controller.loading.value).toBe(true)
    expect(controller.spies.onLoaded).not.toHaveBeenCalled()

    second.resolve({ items: [makeProvider(2)], total: 1, page: 1, page_size: 20, pages: 1 })
    await secondLoad

    expect(controller.providers.value).toEqual([makeProvider(2)])
    expect(controller.loading.value).toBe(false)
    expect(controller.spies.onLoaded).toHaveBeenCalledTimes(1)
  })

  // Unmounting a component while a provider page request is in flight triggers
  // the composable's onUnmounted hook. The active AbortSignal must abort and a
  // late resolution must not run completion callbacks.
  it('aborts the in-flight request when the owning component unmounts', async () => {
    const pending = deferred<BasePaginationResponse<Provider>>()
    let capturedSignal: AbortSignal | undefined
    listProviders.mockImplementationOnce(
      (_page: number, _size: number, _params: unknown, options?: { signal?: AbortSignal }) => {
        capturedSignal = options?.signal
        return pending.promise
      },
    )

    const onLoaded = vi.fn().mockResolvedValue(undefined)
    let loadPromise!: Promise<void>
    const Host = defineComponent({
      setup() {
        const controller = createController({ onLoaded })
        loadPromise = controller.load()
        return () => null
      },
    })

    const wrapper = mount(Host)
    expect(capturedSignal?.aborted).toBe(false)

    wrapper.unmount()
    expect(capturedSignal?.aborted).toBe(true)

    pending.resolve({ items: [makeProvider(1)], total: 1, page: 1, page_size: 20, pages: 1 })
    await loadPromise
    expect(onLoaded).not.toHaveBeenCalled()
  })

  // An ordinary server failure rejects listProviders with a standard Error.
  // Awaiting load must reject with that error, clear loading, and skip onLoaded.
  it('rethrows non-cancellation transport errors and clears loading', async () => {
    listProviders.mockRejectedValueOnce(new Error('Server error'))
    const controller = createController()

    await expect(controller.load()).rejects.toThrow('Server error')
    expect(controller.loading.value).toBe(false)
    expect(controller.spies.onLoaded).not.toHaveBeenCalled()
  })

  // Transport cancellation surfaces as Axios CanceledError or DOM AbortError.
  // Both cancellation shapes must resolve silently without logging or running
  // completion callbacks, while still releasing the loading indicator.
  it.each([{ name: 'CanceledError', code: 'ERR_CANCELED' }, { name: 'AbortError' }])(
    'absorbs cancellation error shape %j without throwing',
    async (cancelError) => {
      listProviders.mockRejectedValueOnce(cancelError)
      const controller = createController()

      await expect(controller.load()).resolves.toBeUndefined()
      expect(controller.loading.value).toBe(false)
      expect(controller.spies.onLoaded).not.toHaveBeenCalled()
    },
  )

  // Unmounting during the 300ms search debounce window must cancel the scheduled
  // timer before it fires. Advancing fake timers past the window must issue no
  // orphan list request and invoke no daily statistics callback.
  it('cancels a pending debounced reload when the component unmounts', async () => {
    const refreshTodayStats = vi.fn().mockResolvedValue(undefined)
    let triggerDebounced!: () => void
    const Host = defineComponent({
      setup() {
        const controller = createController({ refreshTodayStats })
        triggerDebounced = controller.debouncedReload
        return () => null
      },
    })

    const wrapper = mount(Host)
    triggerDebounced()
    wrapper.unmount()

    vi.advanceTimersByTime(350)
    await flushPromises()

    expect(listProviders).not.toHaveBeenCalled()
    expect(refreshTodayStats).not.toHaveBeenCalled()
  })

  // Starting an explicit manual load during the 300ms debounce window supersedes
  // the scheduled filter timer. Advancing timers past 300ms must not abort the
  // in-flight explicit load or fire a second background request.
  it('cancels a pending debounced reload when an explicit load starts', async () => {
    const pending = deferred<BasePaginationResponse<Provider>>()
    let capturedSignal: AbortSignal | undefined
    listProviders.mockImplementationOnce(
      (_page: number, _size: number, _params: unknown, options?: { signal?: AbortSignal }) => {
        capturedSignal = options?.signal
        return pending.promise
      },
    )

    const controller = createController()
    controller.debouncedReload()
    const explicitLoad = controller.load()

    vi.advanceTimersByTime(350)
    expect(capturedSignal?.aborted).toBe(false)
    expect(listProviders).toHaveBeenCalledTimes(1)

    pending.resolve({ items: [makeProvider(7)], total: 1, page: 1, page_size: 20, pages: 1 })
    await explicitLoad
    expect(controller.providers.value).toEqual([makeProvider(7)])
  })

  // Preempting the initial lightweight load with an explicit reload accepts full
  // rows before any lite response completes. Subsequent load calls must omit the
  // initial-only lite query flag once that full page has been accepted.
  it('clears isFirstLoad after an initial lite load is preempted by reload', async () => {
    listProviders.mockImplementationOnce(
      (_page: number, _size: number, _params: unknown, options?: { signal?: AbortSignal }) =>
        new Promise<BasePaginationResponse<Provider>>((_resolve, reject) => {
          options?.signal?.addEventListener('abort', () => {
            reject({ name: 'AbortError' })
          })
        }),
    )

    const controller = createController()
    const firstLoad = controller.load()
    await controller.reload()
    await firstLoad

    listProviders.mockClear()
    await controller.load()
    expect(listProviders.mock.calls[0]?.[2]).not.toHaveProperty('lite')
  })
})
