import { describe, expect, it } from 'vitest'
import {
  defaultGroupOpenAIFastAllowedTiers,
  normalizeGroupOpenAIFastAllowedTiers,
  normalizeGroupOpenAIFastDisallowedAction,
  normalizeGroupOpenAIFastPolicy,
  reconcileGroupOpenAIFastAllowedTiers,
} from '../groupsOpenAIFast'
import en from '@/i18n/locales/en/admin/overview'
import zh from '@/i18n/locales/zh/admin/overview'

// groupsOpenAIFast.spec.ts checks normalized group Fast policies, permitted accelerated tier
// sets, disallowed-tier actions, and bilingual labels for their group form controls. Stored
// policy values remain available to provider execution, while missing or unsupported input
// resolves to the form defaults used during submission.

describe('groupsOpenAIFast', () => {
  // Supported group Fast policies and an unknown value pass through normalization. Recognized
  // policies remain unchanged and the unsupported value selects the follow-request default for
  // storage.
  it('分组保存策略，执行时按提供商能力应用', () => {
    expect(normalizeGroupOpenAIFastPolicy('force_ultrafast')).toBe('force_ultrafast')
    expect(normalizeGroupOpenAIFastPolicy('unknown')).toBe('follow_request')
  })

  // Missing allowed-tier lists default to priority only while explicit empty lists stay empty.
  // Alias entries normalize to canonical ordering and forced policies re-include their required
  // tier without dropping other enabled tiers.
  it('规范化允许的加速档位集合并与强制模式保持一致', () => {
    expect(defaultGroupOpenAIFastAllowedTiers()).toEqual(['priority'])
    expect(normalizeGroupOpenAIFastAllowedTiers(undefined)).toEqual(['priority'])
    expect(normalizeGroupOpenAIFastAllowedTiers([])).toEqual([])
    expect(normalizeGroupOpenAIFastAllowedTiers(['ultrafast', 'fast', 'priority'])).toEqual([
      'priority',
      'ultrafast',
    ])
    expect(reconcileGroupOpenAIFastAllowedTiers('force_priority', ['ultrafast'])).toEqual([
      'priority',
      'ultrafast',
    ])
    expect(reconcileGroupOpenAIFastAllowedTiers('force_ultrafast', ['priority'])).toEqual([
      'priority',
      'ultrafast',
    ])
    expect(reconcileGroupOpenAIFastAllowedTiers('follow_request', ['priority'])).toEqual([
      'priority',
    ])
  })

  // Disallowed-tier actions accept block, downgrade, and filter case-insensitively and default
  // empty or unsupported values to downgrade.
  it('规范化禁用档位处理方式并默认使用 downgrade', () => {
    expect(normalizeGroupOpenAIFastDisallowedAction('block')).toBe('block')
    expect(normalizeGroupOpenAIFastDisallowedAction(' FILTER ')).toBe('filter')
    expect(normalizeGroupOpenAIFastDisallowedAction('')).toBe('downgrade')
    expect(normalizeGroupOpenAIFastDisallowedAction('unknown')).toBe('downgrade')
  })

  // Both locales supply labels for each policy, allowed-tier switch, and disallowed-tier action
  // the group form can save. The accompanying hint explains the effect of a forced tier on
  // requests using this group.
  it('提供分组加速策略与档位控制的中英文文案', () => {
    for (const locale of [en, zh]) {
      expect(locale.groups.openaiFast).toMatchObject({
        title: expect.any(String),
        followRequest: expect.any(String),
        force: expect.any(String),
        forceUltrafast: expect.any(String),
        forceOff: expect.any(String),
        hint: expect.stringContaining('Ultra Fast'),
        allowedTiers: expect.any(String),
        allowPriority: expect.any(String),
        allowPriorityHint: expect.any(String),
        allowUltrafast: expect.any(String),
        allowUltrafastHint: expect.any(String),
        disallowedAction: expect.any(String),
        disallowedActionHint: expect.any(String),
        actionBlock: expect.any(String),
        actionDowngrade: expect.any(String),
        actionFilter: expect.any(String),
      })
    }
  })
})
