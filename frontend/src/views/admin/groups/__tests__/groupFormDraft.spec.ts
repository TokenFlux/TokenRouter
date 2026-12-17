import { describe, expect, it, vi } from 'vitest'
import type { AdminGroup } from '@/api/groups.types'
import { createModelsListState } from '@/components/admin/group/groupsModelsList'
import {
  buildGroupFormGroupOptions,
  buildUpdateGroupRequest,
  createGroupFormDraft,
  hydrateGroupFormDraft,
  hydrateRoutingRulesConcurrently,
  resetGroupFormDraft,
} from '../groupFormDraft'

// groupFormDraft.spec.ts verifies group draft hydration, default_mapped_model
// preservation, concurrent routing-rule provider lookups, cancellation guards,
// and self-exclusion in fallback and provider-copy option builders.

// buildGroup constructs a persisted AdminGroup fixture with optional overrides.
function buildGroup(overrides: Partial<AdminGroup> = {}): AdminGroup {
  return {
    id: 10,
    name: 'Core Group',
    description: 'Primary pool',
    display_brand: 'openai',
    rate_multiplier: 1.2,
    is_exclusive: false,
    status: 'active',
    scheduler_type: 'basic',
    claude_code_only: false,
    fallback_group_id: null,
    fallback_group_id_on_invalid_request: null,
    unavailable_fallback_group_id: null,
    allow_live: false,
    default_mapped_model: 'gpt-5.4-mini',
    model_routing: null,
    model_routing_enabled: false,
    provider_count: 3,
    sort_order: 10,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...overrides,
  } as AdminGroup
}

describe('groupFormDraft', () => {
  // An explicit denial must survive an unrelated group edit. Drafts for new groups
  // and older responses without a saved permission keep the permissive default.
  it('retains a disabled Persistent switch without applying the effort ceiling', () => {
    const draft = createGroupFormDraft()
    expect(draft.openai_persistent_enabled).toBe(true)
    hydrateGroupFormDraft(draft, buildGroup({ openai_persistent_enabled: false }))
    const payload = buildUpdateGroupRequest(draft, [], createModelsListState(), null, (key) => key)
    expect(payload.openai_persistent_enabled).toBe(false)
    hydrateGroupFormDraft(draft, buildGroup({ max_reasoning_effort: 'low' }))
    expect(draft.openai_persistent_enabled).toBe(true)
  })

  // Fixed effort applies to mixed groups independently of the OpenAI-specific switch.
  it('keeps the fixed group policy when Persistent changes', () => {
    const draft = createGroupFormDraft()
    const policy: Partial<AdminGroup> = {
      max_reasoning_effort: 'medium',
      max_reasoning_effort_over_limit: 'deny',
      reasoning_effort_mappings: [
        { model: 'gemini-', match_type: 'prefix', from: 'high', to: 'low' },
      ],
    }
    hydrateGroupFormDraft(
      draft,
      buildGroup({
        ...policy,
        allowed_protocols: ['gemini_generate_content', 'openai_chat_completions'],
      }),
    )
    draft.openai_persistent_enabled = false
    const payload = buildUpdateGroupRequest(draft, [], createModelsListState(), null, (key) => key)
    expect(payload).toMatchObject({ ...policy, openai_persistent_enabled: false })
  })

  // Editing a group with a configured default_mapped_model must preserve that
  // field through hydration and update request serialization, while resetting
  // the draft clears it back to an empty string.
  it('hydrates, submits, and resets default_mapped_model without losing saved values', () => {
    const draft = createGroupFormDraft()
    hydrateGroupFormDraft(draft, buildGroup({ default_mapped_model: 'claude-sonnet-4-6' }))
    expect(draft.default_mapped_model).toBe('claude-sonnet-4-6')

    const payload = buildUpdateGroupRequest(draft, [], createModelsListState(), null, (key) => key)
    expect(payload.default_mapped_model).toBe('claude-sonnet-4-6')
    expect(payload.fallback_group_id).toBe(0)
    expect(payload.fallback_group_id_on_invalid_request).toBe(0)
    expect(payload.unavailable_fallback_group_id).toBe(0)

    resetGroupFormDraft(draft, null)
    expect(draft.default_mapped_model).toBe('')
  })

  // Duplicate provider IDs across routing patterns are fetched once concurrently,
  // failed lookups fall back to `#id`, and stale completions return null.
  it('deduplicates concurrent provider lookups and honors cancellation guards', async () => {
    const getById = vi.fn(async (id: number) => {
      if (id === 99) throw new Error('missing')
      return { id, name: `Provider ${id}` }
    })

    const rules = await hydrateRoutingRulesConcurrently(
      {
        'gpt-*': [7, 8],
        'o3-*': [8, 99],
      },
      getById,
    )
    expect(getById).toHaveBeenCalledTimes(3)
    expect(rules).toEqual([
      {
        pattern: 'gpt-*',
        providers: [
          { id: 7, name: 'Provider 7' },
          { id: 8, name: 'Provider 8' },
        ],
      },
      {
        pattern: 'o3-*',
        providers: [
          { id: 8, name: 'Provider 8' },
          { id: 99, name: '#99' },
        ],
      },
    ])

    const cancelled = await hydrateRoutingRulesConcurrently({ 'gpt-*': [7] }, getById, () => false)
    expect(cancelled).toBeNull()
  })

  // Edit-mode option lists exclude the group being edited from copy and fallback choices.
  it('excludes the edited group ID from copy and fallback option lists', () => {
    const groups = [
      buildGroup({ id: 10, name: 'Self', provider_count: 2 }),
      buildGroup({ id: 11, name: 'Peer', provider_count: 4 }),
      buildGroup({ id: 12, name: 'Inactive', status: 'inactive', provider_count: 1 }),
    ]
    const editOptions = buildGroupFormGroupOptions(groups, (key) => key, 10)
    expect(editOptions.copyProviders.map((item) => item.value)).toEqual([11, 12])
    expect(editOptions.unavailableFallback.map((item) => item.value)).toEqual([null, 11])
    expect(editOptions.invalidRequestFallback.map((item) => item.value)).toEqual([null, 11])
    expect(editOptions.clientFallback.map((item) => item.value)).toEqual([null, 11])
  })

  // Client fallback options allow non-cyclic restricted groups for surface chaining
  // while excluding targets that loop back to the edited group, and request builders
  // reject empty allowed-client selections when claude_code_only is enabled.
  it('supports surface-chained client fallbacks and validates claude_code_allowed_clients', () => {
    const groups = [
      buildGroup({
        id: 10,
        name: 'CLI Only',
        claude_code_only: true,
        claude_code_allowed_clients: ['cli'],
      }),
      buildGroup({
        id: 11,
        name: 'Desktop Only',
        claude_code_only: true,
        claude_code_allowed_clients: ['desktop'],
        fallback_group_id: 13,
      }),
      buildGroup({
        id: 12,
        name: 'Cyclic Back To 10',
        claude_code_only: true,
        claude_code_allowed_clients: ['vscode'],
        fallback_group_id: 10,
      }),
      buildGroup({
        id: 13,
        name: 'Open Pool',
        claude_code_only: false,
      }),
    ]

    const editOptions = buildGroupFormGroupOptions(groups, (key) => key, 10)
    expect(editOptions.clientFallback.map((item) => item.value)).toEqual([null, 11, 13])

    const draft = createGroupFormDraft()
    expect(draft.claude_code_allowed_clients).toEqual(['cli', 'desktop', 'vscode', 'sdk', 'other'])

    draft.claude_code_only = true
    draft.claude_code_allowed_clients = []
    expect(() =>
      buildUpdateGroupRequest(draft, [], createModelsListState(), null, (key) => key),
    ).toThrow('admin.groups.claudeCode.clientsRequired')

    draft.claude_code_allowed_clients = ['desktop', 'cli']
    const payload = buildUpdateGroupRequest(draft, [], createModelsListState(), null, (key) => key)
    expect(payload.claude_code_allowed_clients).toEqual(['cli', 'desktop'])
  })
})
