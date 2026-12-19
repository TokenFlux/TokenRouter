import { describe, expect, it } from 'vitest'

import type { ResponsesImagePolicy } from '@/api/groups.types'
import {
  applyCodexImageToolMode,
  applyCodexImageResponsesModel,
  readCodexImageResponsesModel,
  readCodexImageToolMode,
} from '@/utils/codexImageToolMode'

/**
 * codexImageToolMode.spec.ts checks image-tool mode precedence and both
 * persistence cleanup forms. Table cases cover current and legacy keys
 * together with strip policy, then verify complete-object deletion and JSONB
 * null clearing preserve the selected mode without unrelated changes.
 */

describe('Codex 图片工具策略', () => {
  /**
   * Provider settings combine absent, current, legacy, and strip-policy values.
   * The reader must follow strip precedence and current boolean precedence while
   * treating unsupported values as inherited.
   */
  it.each<[string, Record<string, unknown> | undefined, ResponsesImagePolicy]>([
    ['空配置跟随渠道', undefined, 'inherit'],
    ['读取新桥接开关 true', { codex_image_generation_bridge: true }, 'enabled'],
    ['读取新桥接开关 false', { codex_image_generation_bridge: false }, 'disabled'],
    ['兼容旧桥接开关', { codex_image_generation_bridge_enabled: true }, 'enabled'],
    [
      '新桥接开关优先于旧键',
      { codex_image_generation_bridge: false, codex_image_generation_bridge_enabled: true },
      'disabled',
    ],
    [
      'strip 策略优先于桥接开关',
      { codex_image_generation_explicit_tool_policy: 'strip', codex_image_generation_bridge: true },
      'block',
    ],
    [
      '非布尔和非字符串覆盖视为未设置',
      {
        codex_image_generation_bridge: null,
        codex_image_generation_bridge_enabled: 'true',
        codex_image_generation_explicit_tool_policy: null,
      },
      'inherit',
    ],
  ])('%s', (_name, extra, expected) => {
    expect(readCodexImageToolMode(extra)).toBe(expected)
  })

  /**
   * A complete extra object contains conflicting current and legacy overrides.
   * Applying each mode must remove stale keys and preserve the unrelated field
   * in the result.
   */
  it.each<[ResponsesImagePolicy, Record<string, unknown>]>([
    ['inherit', {}],
    ['enabled', { codex_image_generation_bridge: true }],
    ['disabled', { codex_image_generation_bridge: false }],
    ['block', { codex_image_generation_explicit_tool_policy: 'strip' }],
  ])('完整对象以删除方式保存 %s', (mode, expected) => {
    const extra: Record<string, unknown> = {
      untouched: 'keep',
      codex_image_generation_bridge: true,
      codex_image_generation_bridge_enabled: false,
      codex_image_generation_explicit_tool_policy: 'strip',
    }

    expect(applyCodexImageToolMode(extra, mode)).toEqual({ untouched: 'keep', ...expected })
  })

  /**
   * Merge updates require explicit null values to clear persisted override
   * fields. Each selected mode must retain those clear markers except for its
   * active replacement value.
   */
  it.each<[ResponsesImagePolicy, Record<string, unknown>]>([
    [
      'inherit',
      {
        codex_image_generation_bridge: null,
        codex_image_generation_bridge_enabled: null,
        codex_image_generation_explicit_tool_policy: null,
      },
    ],
    [
      'enabled',
      {
        codex_image_generation_bridge: true,
        codex_image_generation_bridge_enabled: null,
        codex_image_generation_explicit_tool_policy: null,
      },
    ],
    [
      'disabled',
      {
        codex_image_generation_bridge: false,
        codex_image_generation_bridge_enabled: null,
        codex_image_generation_explicit_tool_policy: null,
      },
    ],
    [
      'block',
      {
        codex_image_generation_bridge: null,
        codex_image_generation_bridge_enabled: null,
        codex_image_generation_explicit_tool_policy: 'strip',
      },
    ],
  ])('JSONB 合并以 null 方式保存 %s', (mode, expected) => {
    expect(applyCodexImageToolMode({}, mode, 'null')).toEqual(expected)
  })
})

// An override is saved independently from image injection policy and then cleared.
// The explicit blank survives JSON merging so an older stored driver cannot reappear.
it('round-trips and clears the image Responses driver independently of tool policy', () => {
  const extra: Record<string, unknown> = { codex_image_generation_bridge: false }
  applyCodexImageResponsesModel(extra, ' gpt-6.1-sol ')
  expect(readCodexImageResponsesModel(extra)).toBe('gpt-6.1-sol')
  expect(readCodexImageToolMode(extra)).toBe('disabled')
  applyCodexImageResponsesModel(extra, ' ')
  expect(extra.codex_image_responses_model).toBe('')
  expect(readCodexImageResponsesModel(extra)).toBe('')
})
