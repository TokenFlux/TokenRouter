import { describe, expect, it } from 'vitest'
import { modelIconData } from '../modelIconData'
import {
  defaultProviderBrandOptions,
  providerBrandDisplayName,
  providerBrandFilterKey,
  providerServiceLabel,
  providerServiceSearchTerms,
  resolveProviderBrand,
  resolveProviderBrandKey,
} from '../providerBrand'

// providerBrand.spec.ts verifies that group choices, catalog service identifiers
// and aliases resolve to the same local artwork without merging service filters.

describe('品牌目录', () => {
  // Every selectable brand and its searchable spellings must round-trip through
  // the resolver. Only the explicit unknown option may omit its artwork.
  it('所有品牌选项都有独立标识，别名共用图标和配色', () => {
    const keys = new Set<string>()
    for (const { value, label, search_terms } of defaultProviderBrandOptions) {
      const entry = resolveProviderBrand(value)
      expect(entry.label).toBe(label)
      expect(keys.has(entry.key), label).toBe(false)
      keys.add(entry.key)
      for (const alias of search_terms) {
        expect(resolveProviderBrand(alias), alias).toBe(entry)
      }
      if (entry.key === 'unknown') continue
      expect(entry.iconKey, label).toBeTruthy()
      const icon = modelIconData[entry.iconKey!]
      expect(icon?.maskUrl || icon?.paths.length, label).toBeTruthy()
      expect(entry.badgeClass).toContain('dark:')
      expect(entry.iconWrapClass).toContain('dark:')
    }
    expect(defaultProviderBrandOptions.at(-1)?.value).toBe(resolveProviderBrand().label)
  })

  it.each([
    ['abacus', 'Abacus.AI'],
    ['abliteration-ai', 'Abliteration.ai'],
    ['agnes', 'Agnes AI'],
    ['amazon-bedrock', 'Amazon Bedrock'],
    ['github-copilot', 'GitHub Copilot'],
    ['nvidia', 'NVIDIA'],
    ['vispark', 'Vispark'],
    ['watsonx', 'IBM watsonx'],
  ])('厂商 %s 对应可直接选择的分组品牌 %s', (id, label) => {
    expect(providerServiceLabel(id)).toBe(label)
    expect(defaultProviderBrandOptions.some((option) => option.value === label)).toBe(true)
    expect(resolveProviderBrandKey(id)).toBe(id)
    expect(providerBrandFilterKey(label)).toBe(`brand:${id}`)
  })

  it.each([
    ['stepfun-ai-step-plan', 'StepFun'],
    ['azure-cognitive-services', 'Azure'],
    ['google-vertex-anthropic', 'Google'],
    ['kimi-code-plan-cn', 'Moonshot'],
    ['moonshotai-cn', 'Moonshot'],
    ['zhipuai-coding-plan', '智谱'],
    ['tencent-tokenhub', '腾讯混元'],
  ])('%s 使用对应品牌图标并保留目录筛选标识', (id, label) => {
    expect(resolveProviderBrand(id)).toBe(resolveProviderBrand(label))
    expect(providerServiceLabel(id)).toBe(id)
    expect(providerServiceSearchTerms(id)).toEqual(expect.arrayContaining([id, label]))
    expect(providerBrandDisplayName(id)).toBe(label)
  })

  it('保留自定义分组名，避免短别名或厂商词片段误匹配', () => {
    for (const name of ['Innovation', 'Morphology Lab', 'Premium', 'Custom Relay']) {
      expect(resolveProviderBrandKey(name)).toBeNull()
      expect(providerBrandDisplayName(name)).toBe(name)
      expect(resolveProviderBrand(name).iconKey).toBeNull()
    }
    expect(providerBrandFilterKey(' Custom_Relay ')).toBe('custom:customrelay')
    expect(providerBrandFilterKey('')).toBe('brand:unknown')
  })
})
