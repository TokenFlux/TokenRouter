import { describe, expect, it } from 'vitest'
import type { PluginUI } from '@/api/plugins.types'
import { matchPluginPage } from '@/router/pluginPages'

// pluginPages.spec.ts verifies complete path boundaries for components, applications and redirects.
const sample: PluginUI = {
  id: 'test.paths',
  version: '1.0.0',
  name: 'Test',
  styles: [],
  menus: [],
  script: { url: 'example.js', integrity: 'fixture' },
  pages: [
    { id: 'home', title: 'Overview', audience: 'user', route: '/checkin', path: '' },
    {
      id: 'app',
      title: 'Visit',
      audience: 'public',
      route: '/garden',
      path: 'visit',
      aliases: ['/farm'],
      standalone: true,
    },
    { id: 'manage', title: 'Admin', audience: 'admin', route: '/checkin/manage', path: '' },
  ],
}

describe('plugin page routing', () => {
  it('keeps account and administrator pages distinct even with the same relative path', () => {
    expect(matchPluginPage([sample], '/checkin')?.page.id).toBe('home')
    expect(matchPluginPage([sample], '/checkin/manage')?.page.id).toBe('manage')
    expect(matchPluginPage([sample], '/checkin/missing')).toBeUndefined()
  })
  it('preserves descendants only for application entries and retained addresses', () => {
    expect(matchPluginPage([sample], '/farm/orders/12')?.target).toBe('/garden/orders/12')
    expect(matchPluginPage([sample], '/garden')?.target).toBe('/garden/')
    expect(matchPluginPage([sample], '/farmers')).toBeUndefined()
  })
})
