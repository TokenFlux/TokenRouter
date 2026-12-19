import { describe, expect, it } from 'vitest'
import { useNavigationLoading } from '../useNavigationLoading'

// useNavigationLoading.spec.ts checks navigation progress phases using explicit
// navigation identifiers. Delayed completion and animation callbacks are exercised
// against newer navigation so the visible indicator follows the current route operation
// and its finishing animation.

describe('导航加载反馈', () => {
  // Navigation begins and completes before its finishing animation callback arrives. The
  // indicator must remain visible through completion and disappear only after
  // finishNavigation receives its identifier.
  it('导航开始立即可见，快速完成后等动画结束再隐藏', () => {
    const state = useNavigationLoading()
    const id = state.startNavigation()
    expect(state.isLoading.value).toBe(true)
    expect(state.isNavigating.value).toBe(true)

    state.endNavigation(id)
    expect(state.isLoading.value).toBe(true)
    expect(state.isNavigating.value).toBe(false)
    state.finishNavigation(id)
    expect(state.isLoading.value).toBe(false)
  })

  // Two navigations start before the first completion callback arrives. Completing the old
  // identifier must leave the newer navigation active until its own completion runs.
  it('旧导航的完成回调不能结束新的导航', () => {
    const state = useNavigationLoading()
    const first = state.startNavigation()
    const second = state.startNavigation()
    state.endNavigation(first)
    expect(state.isNavigating.value).toBe(true)
    state.endNavigation(second)
    expect(state.isNavigating.value).toBe(false)
  })

  // A new navigation starts while the previous completion animation is pending. Old
  // animation callbacks must leave both the newer loading and completion phases visible.
  it('旧完成动画不能隐藏下一次导航', () => {
    const state = useNavigationLoading()
    const first = state.startNavigation()
    state.endNavigation(first)
    const second = state.startNavigation()
    state.finishNavigation(first)
    expect(state.isLoading.value).toBe(true)
    state.endNavigation(second)
    state.finishNavigation(first)
    expect(state.isLoading.value).toBe(true)
    state.finishNavigation(second)
    expect(state.isLoading.value).toBe(false)
  })

  // Resetting returns the indicator to idle and advances the navigation identifier so
  // callbacks holding the earlier identifier cannot reactivate it.
  it('重置使旧回调失效', () => {
    const state = useNavigationLoading()
    const id = state.startNavigation()
    state.endNavigation(id)
    state.resetState()
    state.endNavigation(id)
    expect(state.isLoading.value).toBe(false)
  })
})
