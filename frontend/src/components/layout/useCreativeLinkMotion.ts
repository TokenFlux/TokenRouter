import { computed, onScopeDispose, ref, shallowRef, watch, type Ref } from 'vue'
import { usePreferredReducedMotion } from '@vueuse/core'

// useCreativeLinkMotion.ts staggers the three cards by letting each follow
// the preceding card. Reversing the order on exit preserves in-flight motion.

function spring() {
  let position = 0
  let velocity = 0
  return {
    get value() {
      return position
    },
    step(target: number, frequency: number, damping: number, dt: number) {
      velocity += ((target - position) * frequency ** 2 - 2 * damping * frequency * velocity) * dt
      position += velocity * dt
    },
    settled(target: number) {
      return Math.abs(position - target) < 0.001 && Math.abs(velocity) < 0.015
    },
    reset(target: number) {
      position = target
      velocity = 0
    },
  }
}

export function useCreativeLinkMotion(isDark: Ref<boolean>) {
  const preference = usePreferredReducedMotion()
  const disabled = computed(() => isDark.value || preference.value === 'reduce')
  const focused = ref(false)
  const back = spring()
  const middle = spring()
  const front = spring()
  const x = spring()
  const y = spring()
  let pointer: { x: number; y: number } | undefined
  let frame = 0
  let previous = 0

  function snapshot() {
    return {
      back: back.value,
      middle: middle.value,
      front: front.value,
      x: x.value,
      y: y.value,
      roll: Math.max(-1, Math.min(1, (back.value - front.value) * 1.6)),
    }
  }
  const pose = shallowRef(snapshot())

  function rest(open = 0, targetX = 0, targetY = 0) {
    back.reset(open)
    middle.reset(open)
    front.reset(open)
    x.reset(targetX)
    y.reset(targetY)
    pose.value = snapshot()
  }

  function tick(now: number) {
    frame = 0
    const open = pointer || focused.value ? 1 : 0
    const targetX = pointer?.x ?? 0
    const targetY = pointer?.y ?? 0
    const leader = open ? back : front
    const follower = open ? front : back
    // Integrate in small steps even after a delayed frame or a backgrounded tab.
    const elapsed = Math.max(1, Math.min(now - previous, 42)) / 1000
    previous = now
    const steps = Math.ceil(elapsed * 180)
    const dt = elapsed / steps
    for (let i = 0; i < steps; i++) {
      leader.step(open, open ? 23 : 27, open ? 0.73 : 0.97, dt)
      middle.step(leader.value, 32, 0.8, dt)
      follower.step(middle.value, 30, 0.78, dt)
      x.step(targetX, 20, 0.85, dt)
      y.step(targetY, 20, 0.85, dt)
    }
    if (
      back.settled(open) &&
      middle.settled(open) &&
      front.settled(open) &&
      x.settled(targetX) &&
      y.settled(targetY)
    ) {
      rest(open, targetX, targetY)
    } else {
      pose.value = snapshot()
      frame = requestAnimationFrame(tick)
    }
  }

  function resume() {
    if (frame || disabled.value) return
    previous = performance.now()
    frame = requestAnimationFrame(tick)
  }

  function stop() {
    if (frame) cancelAnimationFrame(frame)
    frame = 0
    pointer = undefined
  }
  onScopeDispose(stop)

  function trackPointer(event: PointerEvent) {
    if (disabled.value || event.pointerType === 'touch') return
    const rect = (event.currentTarget as HTMLElement).getBoundingClientRect()
    if (!rect.width || !rect.height) return
    pointer = {
      x: (2 * (event.clientX - rect.left)) / rect.width - 1,
      y: (2 * (event.clientY - rect.top)) / rect.height - 1,
    }
    resume()
  }

  function leave() {
    if (!pointer) return
    pointer = undefined
    resume()
  }

  function focus(event: FocusEvent) {
    focused.value = (event.currentTarget as HTMLElement).matches(':focus-visible')
  }

  watch(focused, resume)
  watch(disabled, (off) => {
    if (!off) {
      if (focused.value) resume()
      return
    }
    stop()
    rest()
  })

  return { pose, trackPointer, leave, focus, focused }
}
