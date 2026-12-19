import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import type { RouteLocationNormalized, Router, RouteRecordNormalized } from 'vue-router'

import { useRoutePrefetch } from '../useRoutePrefetch'

// useRoutePrefetch.spec.ts checks lazy route lookup, idle scheduling, cancellation, and
// processed-origin tracking with a mock router. Tests provide timer-backed idle callbacks
// and restore browser scheduling afterward, allowing both ordinary idle execution and
// timeout-triggered dispatch to be observed.

// createMockRoute builds normalized route fields for one exact path. Matching metadata and
// navigation history are empty because these tests exercise path-based prefetch adjacency
// rather than router resolution.
const createMockRoute = (path: string): RouteLocationNormalized => ({
  path,
  name: undefined,
  params: {},
  query: {},
  hash: '',
  fullPath: path,
  matched: [],
  meta: {},
  redirectedFrom: undefined,
})

// createMockRouter supplies lazy component records for supported administrator and user
// routes. All records share one resolving import spy, and only getRoutes is implemented
// because prefetch lookup uses that router surface.
const createMockRouter = (): Router => {
  const mockImportFn = vi.fn().mockResolvedValue({ default: {} })

  const routes: Partial<RouteRecordNormalized>[] = [
    { path: '/admin/dashboard', components: { default: mockImportFn } },
    { path: '/admin/providers', components: { default: mockImportFn } },
    { path: '/admin/users', components: { default: mockImportFn } },
    { path: '/admin/groups', components: { default: mockImportFn } },
    { path: '/admin/subscriptions', components: { default: mockImportFn } },
    { path: '/admin/redeem', components: { default: mockImportFn } },
    { path: '/dashboard', components: { default: mockImportFn } },
    { path: '/keys', components: { default: mockImportFn } },
    { path: '/usage', components: { default: mockImportFn } },
    { path: '/redeem', components: { default: mockImportFn } },
    { path: '/profile', components: { default: mockImportFn } },
  ]

  return {
    getRoutes: () => routes as RouteRecordNormalized[],
  } as Router
}

describe('useRoutePrefetch', () => {
  let originalRequestIdleCallback: typeof window.requestIdleCallback
  let originalCancelIdleCallback: typeof window.cancelIdleCallback
  let mockRouter: Router

  beforeEach(() => {
    mockRouter = createMockRouter()

    originalRequestIdleCallback = window.requestIdleCallback
    originalCancelIdleCallback = window.cancelIdleCallback

    // Run idle callbacks through a timer so cancellation can remove queued work before
    // dispatch while imports still complete asynchronously.
    vi.stubGlobal('requestIdleCallback', (cb: IdleRequestCallback) => {
      const id = setTimeout(() => cb({ didTimeout: false, timeRemaining: () => 50 }), 0)
      return id
    })
    vi.stubGlobal('cancelIdleCallback', (id: number) => clearTimeout(id))
  })

  afterEach(() => {
    vi.restoreAllMocks()

    // Restore captured idle APIs after each test so timeout-specific stubs do not affect
    // scheduling behavior in later cases.
    window.requestIdleCallback = originalRequestIdleCallback
    window.cancelIdleCallback = originalCancelIdleCallback
  })

  describe('triggerPrefetch', () => {
    // An administrator dashboard prefetch is scheduled through the timer-backed idle
    // callback. After dispatch and import completion, the originating path must appear in
    // processed routes.
    it('应该在浏览器空闲时触发预加载', async () => {
      const { triggerPrefetch, prefetchedRoutes } = useRoutePrefetch(mockRouter)
      const route = createMockRoute('/admin/dashboard')

      triggerPrefetch(route)

      await new Promise((resolve) => setTimeout(resolve, 100))

      expect(prefetchedRoutes.value.has('/admin/dashboard')).toBe(true)
    })

    // The same originating route is triggered again after its first batch has completed.
    // The processed-origin set must still contain a single entry for that path.
    it('应该避免重复预加载同一路由', async () => {
      const { triggerPrefetch, prefetchedRoutes } = useRoutePrefetch(mockRouter)
      const route = createMockRoute('/admin/dashboard')

      triggerPrefetch(route)
      await new Promise((resolve) => setTimeout(resolve, 100))

      triggerPrefetch(route)
      await new Promise((resolve) => setTimeout(resolve, 100))

      expect(prefetchedRoutes.value.size).toBe(1)
    })
  })

  describe('cancelPendingPrefetch', () => {
    // A route schedules idle work and is cancelled immediately before it runs. The
    // processed-route set must remain empty at the synchronous cancellation check.
    it('应该取消挂起的预加载任务', () => {
      const { triggerPrefetch, cancelPendingPrefetch, prefetchedRoutes } =
        useRoutePrefetch(mockRouter)
      const route = createMockRoute('/admin/dashboard')

      triggerPrefetch(route)
      cancelPendingPrefetch()

      expect(prefetchedRoutes.value.size).toBe(0)
    })
  })

  describe('路由变化时取消之前的预加载', () => {
    // Two different routes are triggered before the first idle callback runs. After
    // waiting for dispatch, the latest originating route must be recorded as processed.
    it('应该在路由变化时取消之前的预加载任务', async () => {
      const { triggerPrefetch, prefetchedRoutes } = useRoutePrefetch(mockRouter)

      triggerPrefetch(createMockRoute('/admin/dashboard'))

      triggerPrefetch(createMockRoute('/admin/users'))

      await new Promise((resolve) => setTimeout(resolve, 100))

      expect(prefetchedRoutes.value.has('/admin/users')).toBe(true)
    })
  })

  describe('requestIdleCallback 超时处理', () => {
    // The idle stub invokes its callback only after the configured timeout with no
    // remaining idle budget. The originating route must still be processed after dispatch.
    it('超时后仍能正常执行预加载', async () => {
      vi.stubGlobal(
        'requestIdleCallback',
        (cb: IdleRequestCallback, options?: IdleRequestOptions) => {
          const timeout = options?.timeout || 2000
          return setTimeout(() => cb({ didTimeout: true, timeRemaining: () => 0 }), timeout)
        },
      )

      const { triggerPrefetch, prefetchedRoutes } = useRoutePrefetch(mockRouter)
      const route = createMockRoute('/dashboard')

      triggerPrefetch(route)

      await new Promise((resolve) => setTimeout(resolve, 2100))

      expect(prefetchedRoutes.value.has('/dashboard')).toBe(true)
    })
  })

  describe('预加载失败处理', () => {
    // A normal mock router is used to invoke triggerPrefetch inside a synchronous
    // exception assertion. Scheduling must not throw synchronously; this case does not
    // simulate an import rejection.
    it('预加载失败时应该静默处理不影响页面功能', async () => {
      const { triggerPrefetch } = useRoutePrefetch(mockRouter)
      const route = createMockRoute('/admin/dashboard')

      expect(() => triggerPrefetch(route)).not.toThrow()
    })
  })

  describe('无 router 时的行为', () => {
    // Prefetch is triggered with no router instance while adjacency exists for the origin.
    // After idle dispatch, no component imports can be found and no origin is recorded.
    it('没有传入 router 时应该正常工作但不执行预加载', async () => {
      const { triggerPrefetch, prefetchedRoutes } = useRoutePrefetch()
      const route = createMockRoute('/admin/dashboard')

      triggerPrefetch(route)
      await new Promise((resolve) => setTimeout(resolve, 100))

      expect(prefetchedRoutes.value.size).toBe(0)
    })
  })
})
