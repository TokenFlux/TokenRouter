import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'
import ts from 'typescript'
import { build as viteBuild } from 'vite'
import { describe, expect, it, vi } from 'vitest'
import { nodes, parseScript, parseVue, readSource } from '@/__tests__/helpers/sourceSyntax'
import viteConfig from '../../vite.config'

// vendorChunkSplitting.spec.ts checks lazy vendor chunk assignment and route-level
// import boundaries for Creative Studio and authentication background media libraries.
// Shared startup imports pull vendor-misc into index.html modulepreload links, so
// Fabric, Cropper, and Lottie stay in dedicated vendor chunks and behind dynamic
// route or component imports while shared Vue runtime modules remain in vendor-vue.

vi.mock('vite-plugin-checker', () => ({ default: () => ({ name: 'checker-test-stub' }) }))

// dynamicImportSpecifiers returns literal module specifiers passed to dynamic import() calls.
function dynamicImportSpecifiers(script: ts.SourceFile): string[] {
  return nodes(script, ts.isCallExpression)
    .filter((node) => node.expression.kind === ts.SyntaxKind.ImportKeyword)
    .flatMap((node) => node.arguments.filter(ts.isStringLiteral).map((argument) => argument.text))
}

// isTypeOnlyImportDeclaration reports whether node carries explicit TypeScript
// type-only import syntax, covering top-level import type clauses and named import
// lists whose bindings all use inline type modifiers. Unmarked and side-effect imports return false.
function isTypeOnlyImportDeclaration(node: ts.ImportDeclaration): boolean {
  const clause = node.importClause
  if (!clause) return false
  if (clause.isTypeOnly) return true
  if (clause.name) return false
  const bindings = clause.namedBindings
  if (!bindings || !ts.isNamedImports(bindings) || bindings.elements.length === 0) {
    return false
  }
  return bindings.elements.every((element) => element.isTypeOnly)
}

// runtimeStaticImportSpecifiers returns static import specifiers from declarations
// without explicit whole-clause or all-inline type modifiers, flagging unmarked,
// mixed, default, namespace, and side-effect imports.
function runtimeStaticImportSpecifiers(script: ts.SourceFile): string[] {
  return nodes(script, ts.isImportDeclaration)
    .filter((node) => !isTypeOnlyImportDeclaration(node))
    .map((node) => (ts.isStringLiteral(node.moduleSpecifier) ? node.moduleSpecifier.text : ''))
}

// writeFixtureFile creates parent directories and writes UTF-8 source text for a
// temporary Rolldown build fixture.
function writeFixtureFile(filePath: string, content: string): void {
  mkdirSync(dirname(filePath), { recursive: true })
  writeFileSync(filePath, content, 'utf8')
}

describe('Vendor chunk splitting for lazy media and canvas dependencies', () => {
  // Production chunk naming routes Fabric, Cropper packages, and Lottie away from
  // vendor-misc by exact package name across POSIX, pnpm, Windows, and virtual IDs.
  // Parent checkout folders or unrelated scoped packages with matching segment names
  // must never move shared dependencies or application sources into those vendor chunks.
  it('assigns Fabric, Cropper, and Lottie by exact package name without matching parent paths', async () => {
    const config = await viteConfig({ mode: 'production', command: 'build' })
    const output = config.build?.rolldownOptions?.output
    if (!output || Array.isArray(output)) {
      throw new Error('Expected one production output configuration')
    }
    const splitting = output.codeSplitting
    if (!splitting || typeof splitting === 'boolean') {
      throw new Error('Expected object codeSplitting configuration')
    }
    const group = splitting.groups?.[0]
    const nameFn = group?.name
    if (typeof nameFn !== 'function') {
      throw new Error('Expected vendor chunk naming callback')
    }

    type NameContext = Parameters<typeof nameFn>[1]
    const stubCtx = {
      getModuleInfo: () => null,
    } as unknown as NameContext
    const chunkName = (id: string) => nameFn(id, stubCtx)

    expect(chunkName('/node_modules/fabric/dist/index.min.mjs')).toBe('vendor-fabric')
    expect(
      chunkName('/node_modules/.pnpm/fabric@7.4.0/node_modules/fabric/dist/index.min.mjs'),
    ).toBe('vendor-fabric')
    expect(chunkName('C:\\repo\\frontend\\node_modules\\fabric\\dist\\index.min.mjs')).toBe(
      'vendor-fabric',
    )

    expect(chunkName('/node_modules/cropperjs/dist/cropper.esm.js')).toBe('vendor-cropper')
    expect(chunkName('/node_modules/@cropper/elements/dist/elements.esm.js')).toBe('vendor-cropper')
    expect(chunkName('/node_modules/@cropper/utils/dist/utils.esm.js')).toBe('vendor-cropper')

    expect(
      chunkName(
        '\0/repo/frontend/node_modules/lottie-web/build/player/lottie.js?commonjs-es-import',
      ),
    ).toBe('vendor-lottie')

    expect(chunkName('/work/fabric/TokenRouter/frontend/node_modules/axios/index.js')).toBe(
      'vendor-misc',
    )
    expect(chunkName('/work/cropperjs/TokenRouter/frontend/node_modules/dompurify/index.js')).toBe(
      'vendor-misc',
    )
    expect(chunkName('/work/lottie-web/TokenRouter/frontend/node_modules/marked/index.js')).toBe(
      'vendor-misc',
    )
    expect(chunkName('/node_modules/@other/fabric/index.js')).toBe('vendor-misc')
    expect(chunkName('/node_modules/@other/cropperjs/index.js')).toBe('vendor-misc')
    expect(chunkName('/node_modules/@other/lottie-web/index.js')).toBe('vendor-misc')
    expect(chunkName('/work/fabric/TokenRouter/frontend/src/utils/fabric/index.ts')).toBeNull()
    expect(chunkName('/src/components/creative/CreativeCanvas.vue')).toBeNull()

    expect(chunkName('/node_modules/vue/dist/vue.runtime.esm-bundler.js')).toBe('vendor-vue')
    expect(chunkName('/node_modules/@vue/runtime-core/dist/runtime-core.esm-bundler.js')).toBe(
      'vendor-vue',
    )
    expect(chunkName('/node_modules/axios/index.js')).toBe('vendor-misc')
    expect(chunkName('/node_modules/dompurify/dist/purify.es.mjs')).toBe('vendor-misc')
  })

  // Running a real in-memory Vite/Rolldown build inside a parent directory named
  // after fabric, cropperjs, and lottie-web exercises Rolldown's actual callback
  // invocation and static import graph. The entry graph may preload vendor-misc,
  // while Fabric, Cropper, and Lottie remain isolated to lazy dynamic imports.
  it('keeps Fabric, Cropper, and Lottie out of entry static imports during an in-memory Rolldown build under matching parent directories', async () => {
    const tempBase = mkdtempSync(join(tmpdir(), 'tr-split-'))
    const projectDir = join(tempBase, 'fabric', 'cropperjs', 'lottie-web', 'frontend')
    try {
      const config = await viteConfig({ mode: 'production', command: 'build' })
      const output = config.build?.rolldownOptions?.output
      if (!output || Array.isArray(output)) {
        throw new Error('Expected one production output configuration')
      }

      writeFixtureFile(join(projectDir, 'package.json'), '{"type":"module"}\n')
      writeFixtureFile(
        join(projectDir, 'node_modules/axios/package.json'),
        '{"name":"axios","type":"module","main":"index.js"}\n',
      )
      writeFixtureFile(
        join(projectDir, 'node_modules/axios/index.js'),
        'export const httpClient = "axios-client"\n',
      )
      writeFixtureFile(
        join(projectDir, 'node_modules/@other/fabric/package.json'),
        '{"name":"@other/fabric","type":"module","main":"index.js"}\n',
      )
      writeFixtureFile(
        join(projectDir, 'node_modules/@other/fabric/index.js'),
        'export const scopedOther = "other-fabric"\n',
      )
      writeFixtureFile(
        join(projectDir, 'node_modules/fabric/package.json'),
        '{"name":"fabric","type":"module","main":"index.js"}\n',
      )
      writeFixtureFile(
        join(projectDir, 'node_modules/fabric/index.js'),
        'export const Canvas = class FabricCanvas {}\n',
      )
      writeFixtureFile(
        join(projectDir, 'node_modules/@cropper/elements/package.json'),
        '{"name":"@cropper/elements","type":"module","main":"index.js"}\n',
      )
      writeFixtureFile(
        join(projectDir, 'node_modules/@cropper/elements/index.js'),
        'export const cropperElement = "cropper-el"\n',
      )
      writeFixtureFile(
        join(projectDir, 'node_modules/cropperjs/package.json'),
        '{"name":"cropperjs","type":"module","main":"index.js"}\n',
      )
      writeFixtureFile(
        join(projectDir, 'node_modules/cropperjs/index.js'),
        'import { cropperElement } from "@cropper/elements"; export const Cropper = cropperElement\n',
      )
      writeFixtureFile(
        join(projectDir, 'node_modules/lottie-web/package.json'),
        '{"name":"lottie-web","type":"module","main":"index.js"}\n',
      )
      writeFixtureFile(
        join(projectDir, 'node_modules/lottie-web/index.js'),
        'export default { loadAnimation() { return "lottie" } }\n',
      )
      writeFixtureFile(
        join(projectDir, 'src/utils/fabric/helper.js'),
        'export const localFabricHelper = "app-local"\n',
      )
      writeFixtureFile(
        join(projectDir, 'src/entry.js'),
        [
          'import { httpClient } from "axios"',
          'import { scopedOther } from "@other/fabric"',
          'import { localFabricHelper } from "./utils/fabric/helper.js"',
          'globalThis.__startup = [httpClient, scopedOther, localFabricHelper]',
          'globalThis.__loadCreative = () => Promise.all([import("fabric"), import("cropperjs")])',
          'globalThis.__loadAuth = () => import("lottie-web")',
        ].join('\n'),
      )

      const built = await viteBuild({
        configFile: false,
        root: projectDir,
        logLevel: 'silent',
        build: {
          write: false,
          minify: false,
          rolldownOptions: {
            input: join(projectDir, 'src/entry.js'),
            output: {
              strictExecutionOrder: output.strictExecutionOrder,
              codeSplitting: output.codeSplitting,
            },
          },
        },
      })

      const bundleOutput = Array.isArray(built) ? built[0] : built
      if (!bundleOutput || !('output' in bundleOutput)) {
        throw new Error('Expected RollupOutput from in-memory build')
      }
      const chunks = bundleOutput.output.filter((item) => item.type === 'chunk')
      const chunkByFile = new Map(chunks.map((chunk) => [chunk.fileName, chunk]))
      const entryChunk = chunks.find((chunk) => chunk.isEntry)
      if (!entryChunk) {
        throw new Error('Expected entry chunk in build output')
      }

      const reachableStatic = new Set<string>()
      const queue = [entryChunk.fileName]
      while (queue.length > 0) {
        const current = queue.shift()!
        if (reachableStatic.has(current)) continue
        reachableStatic.add(current)
        const chunk = chunkByFile.get(current)
        for (const imported of chunk?.imports ?? []) {
          queue.push(imported)
        }
      }

      const allNames = chunks.map((chunk) => chunk.fileName)
      expect(allNames.some((name) => name.includes('vendor-fabric'))).toBe(true)
      expect(allNames.some((name) => name.includes('vendor-cropper'))).toBe(true)
      expect(allNames.some((name) => name.includes('vendor-lottie'))).toBe(true)
      expect(allNames.some((name) => name.includes('vendor-misc'))).toBe(true)

      const staticNames = [...reachableStatic]
      expect(staticNames.some((name) => name.includes('vendor-misc'))).toBe(true)
      expect(staticNames.some((name) => name.includes('vendor-fabric'))).toBe(false)
      expect(staticNames.some((name) => name.includes('vendor-cropper'))).toBe(false)
      expect(staticNames.some((name) => name.includes('vendor-lottie'))).toBe(false)
      expect(entryChunk.code).toContain('app-local')
    } finally {
      rmSync(tempBase, { recursive: true, force: true })
    }
  })

  // AuthLayout statically imports AuthBackground, so any runtime static import of
  // lottie-web in AuthBackground would pull vendor-lottie into the authentication shell
  // before mount. AuthBackground must request lottie-web dynamically and restrict static
  // lottie-web declarations to erased whole-clause or inline TypeScript type imports,
  // while side-effect, default, namespace, and value named imports remain flagged.
  it('keeps lottie-web behind dynamic import in AuthBackground and distinguishes inline type imports', () => {
    const sample = parseScript(
      [
        "import type { LottiePlayer } from 'pkg-whole-type'",
        "import { type AnimationItem, type LottiePlayer as LP } from 'pkg-inline-type'",
        "import { type AnimationItem as AI, loadAnimation } from 'pkg-mixed'",
        "import player from 'pkg-default'",
        "import * as ns from 'pkg-namespace'",
        "import 'pkg-side-effect'",
      ].join('\n'),
    )
    expect(runtimeStaticImportSpecifiers(sample)).toEqual([
      'pkg-mixed',
      'pkg-default',
      'pkg-namespace',
      'pkg-side-effect',
    ])

    const { script } = parseVue('components/auth/AuthBackground.vue')
    expect(dynamicImportSpecifiers(script)).toContain('lottie-web')
    expect(runtimeStaticImportSpecifiers(script)).not.toContain('lottie-web')
  })

  // User routes register every view at startup, so a static CreativeStudioView import
  // would pull vendor-fabric and vendor-cropper into the initial application graph.
  // The route table must load CreativeStudioView through a dynamic import expression
  // without runtime static imports of creative canvas modules.
  it('loads CreativeStudioView dynamically from the user route table', () => {
    const script = parseScript(readSource('router/routes/user.ts'))
    expect(dynamicImportSpecifiers(script)).toContain('@/views/user/CreativeStudioView.vue')
    expect(
      runtimeStaticImportSpecifiers(script).filter(
        (specifier) =>
          specifier.includes('Creative') ||
          specifier.includes('Cropper') ||
          specifier === 'fabric' ||
          specifier === 'cropperjs' ||
          specifier.startsWith('@cropper/'),
      ),
    ).toEqual([])
  })
})
