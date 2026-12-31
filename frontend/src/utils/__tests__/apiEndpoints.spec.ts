import { describe, it, expect } from 'vitest'
import { resolveAPIEndpoints, resolveEndpointAddress, gatewayRoot } from '../apiEndpoints'

// apiEndpoints.spec.ts exercises browser origin resolution, validation and the
// common protocol root used by client settings and CC Switch.
describe('API endpoint resolution', () => {
  const origin = 'https://console.example:9443'
  it.each(['/', '/proxy/v1beta', '/path%20name'])('resolves %s against the actual site', (path) => {
    expect(resolveEndpointAddress(path, origin)).toBe(origin + path)
  })
  it.each(['https://api.example.com/v1', 'http://127.0.0.1:8080', 'https://[::1]:9443/proxy'])(
    'keeps explicit %s',
    (url) => {
      expect(resolveEndpointAddress(url, origin)).toBe(url)
    },
  )
  it.each([
    '',
    'abc',
    'api.example/v1',
    '//host/v1',
    '/\\other',
    '/a b',
    '/bad%xx',
    '/v1?',
    '/v1#',
    '/a%0a',
    'https://',
    'https://:80',
    'https://a:65536',
    'https://[no]',
    'https://user:pass@example.com',
    'https://a/?token=bad',
    'file:///v1',
  ])('rejects %s', (url) => {
    expect(resolveEndpointAddress(url, origin)).toBeNull()
  })
  it('does not silently change the selected destination on corrupt settings', () => {
    const route = { id: 'x', name: 'X', endpoint: '/v1', description: '' }
    expect(resolveAPIEndpoints(undefined)).toBeNull()
    expect(resolveAPIEndpoints(null)).toBeNull()
    expect(resolveAPIEndpoints([route, route])).toBeNull()
    expect(resolveAPIEndpoints([route, { ...route, id: 'bad', endpoint: 'abc' }])).toBeNull()
    expect(resolveAPIEndpoints([])).toEqual([])
    expect(resolveAPIEndpoints([route, { ...route, id: 'y' }])).toHaveLength(2)
    expect(route.endpoint).toBe('/v1')
  })
  it('removes only the terminal version', () => {
    expect(gatewayRoot(origin + '/v1/tenant/v1beta/')).toBe(origin + '/v1/tenant')
  })
})
