import assert from 'node:assert/strict'
import test from 'node:test'

// dev.test.mjs verifies that the development mock aligns with the production
// plugin host contract for message interpolation, abort errors, locale tags,
// frozen site metadata, and absence of hardcoded check-in fixtures.

const hostKey = Symbol.for('tokenrouter.plugin.host.v1')
const createdNodes = []

// makeNode constructs a minimal DOM element stub installed before importing Vue
// runtime-dom, which captures globalThis.document once at module load time.
function makeNode(tag) {
  const node = {
    tagName: tag.toUpperCase(),
    nodeType: 1,
    childNodes: [],
    attributes: new Map(),
    style: {},
    className: '',
    textContent: '',
    ownerDocument: null,
    parentNode: null,
    setAttribute(k, v) {
      this.attributes.set(k, String(v))
    },
    removeAttribute(k) {
      this.attributes.delete(k)
    },
    appendChild(child) {
      child.parentNode = this
      this.childNodes.push(child)
      return child
    },
    append(...items) {
      for (const item of items) this.appendChild(item)
    },
    insertBefore(child, anchor) {
      child.parentNode = this
      const idx = anchor ? this.childNodes.indexOf(anchor) : -1
      if (idx >= 0) this.childNodes.splice(idx, 0, child)
      else this.childNodes.push(child)
      return child
    },
    removeChild(child) {
      const idx = this.childNodes.indexOf(child)
      if (idx >= 0) this.childNodes.splice(idx, 1)
      child.parentNode = null
      return child
    },
    addEventListener() {},
    removeEventListener() {},
    get nextSibling() {
      if (!this.parentNode) return null
      const siblings = this.parentNode.childNodes
      return siblings[siblings.indexOf(this) + 1] ?? null
    },
  }
  createdNodes.push(node)
  return node
}

function makeText(text) {
  return {
    nodeType: 3,
    nodeValue: text,
    parentNode: null,
    get nextSibling() {
      if (!this.parentNode) return null
      const siblings = this.parentNode.childNodes
      return siblings[siblings.indexOf(this) + 1] ?? null
    },
  }
}

globalThis.document = {
  body: makeNode('body'),
  head: makeNode('head'),
  createElement: (tag) => makeNode(tag),
  createElementNS: (_ns, tag) => makeNode(tag),
  createTextNode: (text) => makeText(text),
  createComment: (text) => makeText(text),
  querySelector: () => null,
}
globalThis.SVGElement = class {}
globalThis.Element = class {}
globalThis.window = {
  SVGElement: globalThis.SVGElement,
  Element: globalThis.Element,
}
globalThis.__TR_PLUGIN_DEV_ID__ = 'test.dev'

const { createRenderer, defineComponent, h, provide, ref } = await import('vue')
const { HostRequestError, configureMock, definePlugin, useHost, useMessages } =
  await import('../dist/dev/index.js')

// renderTranslator runs useMessages inside a headless Vue renderer with a mock
// host locale so interpolation and fallback rules execute without side effects.
function renderTranslator(localeTag, messages) {
  let translator
  const noop = () => {}
  const renderer = createRenderer({
    patchProp: noop,
    insert: noop,
    remove: noop,
    createElement: (tag) => ({ tag }),
    createText: (text) => ({ text }),
    createComment: (text) => ({ text }),
    setText: noop,
    setElementText: noop,
    parentNode: () => null,
    nextSibling: () => null,
  })
  const Child = defineComponent({
    setup() {
      translator = useMessages(messages)
      return () => h('div')
    },
  })
  const Root = defineComponent({
    setup() {
      provide(hostKey, { locale: ref(localeTag) })
      return () => h(Child)
    },
  })
  renderer.render(h(Root), {})
  return translator
}

test('useMessages enforces own-property interpolation and zh-Hans fallback', () => {
  const t = renderTranslator('zh-Hans', {
    en: { greet: 'Hello {name} {constructor} {toString} {a.b}' },
    'zh-Hans': { greet: '你好 {name} {constructor} {toString} {a.b}' },
  })
  assert.equal(t('greet', { name: 'Ada' }), '你好 Ada {constructor} {toString} {a.b}')
  assert.equal(t('constructor'), 'constructor')

  const baseFallback = renderTranslator('zh-Hans', {
    zh: { title: '中文标题' },
    en: { title: 'English title' },
  })
  assert.equal(baseFallback('title'), '中文标题')
})

test('dev host mounts with zh-Hans option, frozen site, HostRequestError abort, and no checkin fixture', async () => {
  let capturedHost
  definePlugin({
    pages: {
      home: defineComponent({
        setup() {
          capturedHost = useHost()
          return () => h('div', 'ok')
        },
      }),
    },
  })

  assert.ok(capturedHost)
  assert.equal(Object.isFrozen(capturedHost.site), true)

  const optionValues = createdNodes
    .filter((n) => n.tagName === 'OPTION')
    .map((n) => n.value ?? n.attributes.get('value'))
  assert.ok(optionValues.includes('zh-Hans'))
  assert.ok(!optionValues.includes('zh'))

  await assert.rejects(
    () => capturedHost.request('GET', '/status'),
    (err) =>
      err instanceof HostRequestError && err.status === 501 && err.code === 'MOCK_NOT_CONFIGURED',
  )
  await assert.rejects(
    () => capturedHost.request('POST', '/checkin'),
    (err) =>
      err instanceof HostRequestError && err.status === 501 && err.code === 'MOCK_NOT_CONFIGURED',
  )

  const controller = new AbortController()
  controller.abort()
  await assert.rejects(
    () => capturedHost.request('GET', '/any', { signal: controller.signal }),
    (err) => err instanceof HostRequestError && err.status === 0 && err.code === 'ERR_CANCELED',
  )

  const inflight = new AbortController()
  configureMock(async () => {
    inflight.abort()
    throw new DOMException('aborted', 'AbortError')
  })
  await assert.rejects(
    () => capturedHost.request('GET', '/any', { signal: inflight.signal }),
    (err) => err instanceof HostRequestError && err.status === 0 && err.code === 'ERR_CANCELED',
  )
})
