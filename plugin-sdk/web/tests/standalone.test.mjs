import assert from 'node:assert/strict'
import { test } from 'node:test'
import { standalone } from '../dist/standalone.js'

// standalone.test.mjs checks path overrides and the handoff to the host session.
test('uses the runtime mount for deep links and never the release asset base', async () => {
  const root = 'https://example.invalid'
  const meta = {
    content: 'demo.garden',
    dataset: { page: 'garden', mount: '/orchard/', audience: 'user' },
  }
  const calls = []
  globalThis.document = {
    querySelector: () => meta,
    baseURI: root + '/api/v1/plugins/demo.garden/assets/1.2.3/frontend/app/',
  }
  globalThis.location = { origin: root }
  globalThis.window = {
    __TR_STANDALONE__: {
      request(...args) {
        calls.push(args)
        return 7
      },
    },
  }
  try {
    const app = standalone()
    assert.equal(app.link('orders/42'), root + '/orchard/orders/42')
    assert.equal(app.mount, '/orchard/')
    assert.equal(app.assetBase, document.baseURI)
    assert.throws(() => app.link('../other'))
    await assert.rejects(app.request('GET', '/../other'))
    assert.equal(await app.request('GET', '/status'), 7)
    assert.equal(calls.length, 1)
  } finally {
    delete globalThis.document
    delete globalThis.location
    delete globalThis.window
  }
})
