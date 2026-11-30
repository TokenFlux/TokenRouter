import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

// index.spec.ts tests locale catalog deduplication during cold-start initialization and
// concurrent language loads. Fresh module instances isolate loadedLocales and pending
// loader maps so assertions verify single English catalog installation and shared
// in-flight promises without suppressing locale-changed notifications.

describe('i18n catalog loading deduplication', () => {
  beforeEach(() => {
    vi.resetModules()
    localStorage.clear()
    document.cookie = 'tokenrouter_locale=; Max-Age=0; Path=/'
  })

  afterEach(() => {
    vi.restoreAllMocks()
    localStorage.clear()
  })

  // English cold start sets current locale equal to DEFAULT_LOCALE. initI18n must load
  // and install the English catalog once rather than installing it twice.
  it('installs the English catalog only once during an English cold start', async () => {
    localStorage.setItem('tokenrouter_locale', 'en')
    const mod = await import('../index')
    const setLocaleMessageSpy = vi.spyOn(mod.i18n.global, 'setLocaleMessage')

    await mod.initI18n()

    expect(setLocaleMessageSpy).toHaveBeenCalledTimes(1)
    expect(setLocaleMessageSpy.mock.calls[0]?.[0]).toBe('en')
    expect(document.documentElement.lang).toBe('en')
  })

  // Concurrent loadLocaleMessages calls for the same unloaded locale share one active
  // import promise and install that catalog once, while subsequent calls reuse completion.
  it('deduplicates concurrent loadLocaleMessages calls for the same locale', async () => {
    localStorage.setItem('tokenrouter_locale', 'en')
    const mod = await import('../index')
    const setLocaleMessageSpy = vi.spyOn(mod.i18n.global, 'setLocaleMessage')

    await Promise.all([
      mod.loadLocaleMessages('zh-Hans'),
      mod.loadLocaleMessages('zh-Hans'),
      mod.loadLocaleMessages('zh-Hans'),
    ])
    await mod.loadLocaleMessages('zh-Hans')

    const zhInstalls = setLocaleMessageSpy.mock.calls.filter(([code]) => code === 'zh-Hans')
    expect(zhInstalls).toHaveLength(1)
  })
})
