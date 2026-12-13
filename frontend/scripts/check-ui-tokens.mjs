#!/usr/bin/env node
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { pathToFileURL } from 'node:url'
import {
  collectSourceFiles,
  exceptionRanges,
  frontendRoot,
  maskComments,
  parseSource,
  runSourceCheck,
  sourceLocation,
} from './source-analysis.mjs'

// check-ui-tokens.mjs checks frontend utility classes and style declarations
// against the shared UI tokens. Rules cover radii, surface tokens, neutral
// color discipline, font sizes, control dimensions, panel heights, layering,
// theme access, and viewport breakpoints. Tailwind configuration is checked
// separately because its values define which classes are available to every
// component in the application.
//
// A check-ui-allow comment exempts one parsed element opening tag, CSS declaration,
// or JavaScript statement. The source parser supplies ranges that remain stable
// in meaning after formatting. Comment examples are masked before matching, so
// documenting a prohibited class does not itself create a policy violation.

// RULES describes the prohibited source spellings and the corresponding shared
// token choices. Matching remains global so multiple violations receive separate diagnostics.
const RULES = [
  {
    id: 'legacy-radius',
    pattern:
      /(?<![\w-])rounded(?:-(?:t|b|l|r|tl|tr|bl|br|ss|se|es|ee))?-(?:sm|md|lg|xl|2xl|3xl|4xl)(?![\w-])/g,
    message: 'Use semantic rounded-compact/control/surface/dialog classes.',
  },
  {
    id: 'bare-rounded',
    pattern: /(?<![\w-])rounded(?![-\w])/g,
    message: 'Use rounded-compact for the default compact radius.',
  },
  {
    id: 'arbitrary-radius',
    pattern: /(?<![\w-])rounded(?:-(?:t|b|l|r|tl|tr|bl|br|ss|se|es|ee))?-\[/g,
    message: 'Use a semantic radius token, rounded-full, or rounded-none.',
  },
  {
    id: 'legacy-dark-950',
    pattern: /(?<![a-zA-Z0-9])dark-950(?![\w-])|\bcolors\.dark\.950\b/g,
    message: 'dark-950 is retired; use bg-surface or bg-surface-subtle.',
  },
  {
    id: 'off-token-dark-neutral-bg',
    pattern:
      /(?<![\w-])dark:(?:(?:hover|focus|focus-visible|active|disabled|group-hover):)*bg-(?:(?:gray|slate|zinc|neutral|stone)-\d+(?:\/\d+)?|black(?:\/\d+)?)(?![\w-])/g,
    message: 'Use semantic bg-surface* tokens instead of off-token dark neutral backgrounds.',
  },
  {
    id: 'off-token-light-neutral-bg',
    pattern:
      /(?<![\w:-])(?:(?:hover|focus|focus-visible|active|disabled|group-hover):)*bg-(?:slate|zinc|neutral|stone)-(?:50|100|200)(?:\/\d+)?(?![\w-])/g,
    message: 'Use semantic bg-surface* tokens instead of slate/zinc/neutral/stone light surfaces.',
  },
  {
    id: 'neutral-hover-edge',
    pattern:
      /(?<![\w-])(?:group-)?hover:!?(?:border|ring)-(?:black|(?:gray|slate|zinc|stone|neutral|dark)-\d+)(?![\w-])/g,
    message: 'Use the shared hover fill and keep the neutral border or ring at its resting color.',
  },
  {
    id: 'fragmented-neutral-opacity',
    pattern:
      /(?<![\w-])(?:(?:hover|focus|focus-visible|active|disabled|group-hover):)*bg-gray-(?:50|100)\/\d+(?![\w-])|(?<![\w-])dark:(?:(?:hover|focus|focus-visible|active|disabled|group-hover):)*bg-dark-(?:700|800|900)\/\d+(?![\w-])/g,
    message: 'Use semantic bg-surface* tokens instead of fragmented neutral background opacities.',
  },
  {
    id: 'legacy-primary-900-opacity',
    pattern:
      /(?<![\w-])(?:(?:placeholder|hover|focus|focus-visible|active|disabled|group-hover):)*text-primary-900\/\d+(?![\w-])/g,
    message:
      'Use opaque semantic text-ink-ui/secondary/muted (or placeholder:text-ink-muted) instead of text-primary-900 opacity variants.',
  },
  {
    id: 'off-token-neutral-text',
    pattern:
      /(?<![\w-])(?:(?:dark|placeholder|hover|focus|focus-visible|active|disabled|group-hover):)*text-(?:slate|zinc|neutral|stone)-\d+(?:\/\d+)?(?![\w-])/g,
    message:
      'Use semantic text-ink* or gray/dark text utilities instead of slate/zinc/neutral/stone text colors.',
  },
  {
    id: 'tiny-text',
    pattern: /text-\[(?:\d|1[01])(?:\.\d+)?px\]/g,
    message: 'Use text-xs or larger; the minimum font size is 12px.',
  },
  {
    id: 'btn-exact-h9',
    pattern:
      /class=(["'])(?=[^"']*(?<![\w-])h-9(?![\w-]))(?=[^"']*(?<![\w-])btn(?![\w-]))(?![^"']*(?<![\w-])btn-(?:sm|md|lg)(?![\w-]))[^"']*\1/g,
    message: 'Remove redundant h-9 from btn, or select an explicit btn size.',
  },
  {
    id: 'input-exact-h9',
    pattern:
      /class=(["'])(?=[^"']*(?<![\w-])h-9(?![\w-]))(?=[^"']*(?<![\w-])input(?![\w-]))[^"']*\1/g,
    message: 'Remove redundant h-9 from input; its baseline height is 36px.',
  },
  {
    id: 'manual-toggle-track',
    pattern:
      /class=(["'])(?=[^"']*(?<![\w-])h-6(?![\w-]))(?=[^"']*(?<![\w-])w-11(?![\w-]))[^"']*\1|class=(["'])(?=[^"']*(?<![\w-])h-5(?![\w-]))(?=[^"']*(?<![\w-])w-9(?![\w-]))[^"']*\2/g,
    message: 'Use Toggle for switch tracks and their supported sizes.',
  },
  {
    id: 'arbitrary-max-h',
    pattern: /(?<![\w-])max-h-\[\d+(?:\.\d+)?px\]/g,
    message: 'Use max-h-menu-sm/menu/panel, or document a local exception.',
  },
  {
    id: 'nonreactive-dark',
    pattern: /documentElement\s*\.\s*classList\s*\.\s*contains\s*\(\s*(['"])dark\1\s*,?\s*\)/g,
    message: 'Read reactive isDark from useTheme or useChartTheme.',
  },
  {
    id: 'arbitrary-z',
    pattern: /(?<![\w-])z-\[\d+\]/g,
    message: 'Use semantic z-index classes, or document a local stacking exception.',
  },
  {
    id: 'z-index-literal',
    pattern: /\bz-index\s*:\s*\d|\bzIndex\s*[:=]\s*['"]?\d/g,
    message: 'Use CSS z-index variables or Z_INDEX constants, or document a local exception.',
  },
  {
    id: 'literal-width-breakpoint',
    pattern:
      /(?:useMediaQuery|matchMedia)\(\s*['"]\((?:min|max)-width:\s*\d+px|\binnerWidth\s*[<>=]=?\s*\d{3,}|\b\d{3,}\s*[<]=\s*innerWidth\b/g,
    message: 'Use BREAKPOINT_* or MEDIA_* constants from constants/layout.ts.',
  },
]

// Radius declarations allow shared variables, square or circular radii, and CSS
// global values. Arbitrary numeric radii create values outside the shared scale.
const BORDER_RADIUS_DECL = /border-radius\s*:\s*([^;]+);/g
const ALLOWED_RADIUS_VALUE = /^([\s/]|0|9999px|inherit|initial|unset|revert|!important)*$/

// Surface background declarations inspect CSS background and background-color rules
// for hardcoded neutral hex, rgb, or white/black literals instead of surface variables.
const BG_SURFACE_DECL = /^\s*(background(?:-color)?)\s*:\s*([^;]+)/i
const HEX_COLOR = /#([0-9a-f]{3}|[0-9a-f]{6})\b/gi
const RGB_COLOR =
  /\brgba?\(\s*(\d{1,3})\s*[,\s]\s*(\d{1,3})\s*[,\s]\s*(\d{1,3})(?:\s*[,/]\s*([\d.]+%?))?\s*\)/gi
const NEUTRAL_KEYWORD = /\b(?:white|black)\b/i
// A channel spread of 16 or less distinguishes neutral grays from chromatic brand or status fills.
const MAX_NEUTRAL_CHANNEL_SPREAD = 16

/**
 * isNeutralRgb reports whether three RGB channels represent an achromatic neutral gray
 * rather than a brand or semantic hue.
 */
function isNeutralRgb(red, green, blue) {
  return Math.max(red, green, blue) - Math.min(red, green, blue) <= MAX_NEUTRAL_CHANNEL_SPREAD
}

/**
 * parseAlpha converts a CSS numeric or percentage alpha token into a unit-interval
 * fraction so translucent scrollbar and shadow tints remain distinct from opaque surfaces.
 */
function parseAlpha(raw) {
  if (raw === undefined) return 1
  if (raw.endsWith('%')) return Number.parseFloat(raw) / 100
  return Number.parseFloat(raw)
}

/**
 * hasRawNeutralSurfaceColor reports whether a CSS background declaration value embeds
 * an opaque neutral literal (white, black, neutral hex, or high-opacity neutral rgb)
 * outside CSS custom-property references.
 */
function hasRawNeutralSurfaceColor(rawValue) {
  const value = rawValue.replace(/var\([^)]*\)/g, '')
  if (NEUTRAL_KEYWORD.test(value)) return true
  for (const match of value.matchAll(HEX_COLOR)) {
    const hex = match[1]
    const channels =
      hex.length === 3
        ? [hex[0] + hex[0], hex[1] + hex[1], hex[2] + hex[2]]
        : [hex.slice(0, 2), hex.slice(2, 4), hex.slice(4, 6)]
    const [red, green, blue] = channels.map((part) => Number.parseInt(part, 16))
    if (isNeutralRgb(red, green, blue)) return true
  }
  for (const match of value.matchAll(RGB_COLOR)) {
    const red = Number.parseInt(match[1], 10)
    const green = Number.parseInt(match[2], 10)
    const blue = Number.parseInt(match[3], 10)
    if (parseAlpha(match[4]) >= 0.85 && isNeutralRgb(red, green, blue)) return true
  }
  return false
}

/**
 * checkUI reports UI token violations within one parsed source file.
 * Comment text is excluded from matches, and each exception covers its selected
 * syntax unit. Callers receive original file positions for every remaining match.
 */
export function checkUI(text, filename) {
  const parsed = parseSource(text, filename)
  const allowed = exceptionRanges(text, parsed)
  const source = maskComments(text, parsed.comments)
  const violations = []
  for (const rule of RULES) {
    for (const match of source.matchAll(rule.pattern)) {
      if (allowed.some(([start, end]) => match.index >= start && match.index < end)) continue
      violations.push({
        ruleId: rule.id,
        ...sourceLocation(text, match.index),
        message: rule.message,
      })
    }
  }
  for (const match of source.matchAll(BORDER_RADIUS_DECL)) {
    const value = match[1].replace(/var\([^)]*\)/g, '').trim()
    if (ALLOWED_RADIUS_VALUE.test(value)) continue
    if (allowed.some(([start, end]) => match.index >= start && match.index < end)) continue
    violations.push({
      ruleId: 'raw-border-radius',
      ...sourceLocation(text, match.index),
      message: 'Use a radius variable, 0, 9999px, or a CSS global value.',
    })
  }
  for (const unit of parsed.units) {
    if (unit.kind !== 'style') continue
    const [start, end] = unit.range
    if (allowed.some(([allowStart, allowEnd]) => start >= allowStart && start < allowEnd)) continue
    const decl = source.slice(start, end)
    const match = decl.match(BG_SURFACE_DECL)
    if (!match || !hasRawNeutralSurfaceColor(match[2])) continue
    violations.push({
      ruleId: 'raw-surface-bg-color',
      ...sourceLocation(text, start),
      message: 'Use var(--surface-*) tokens instead of hardcoded neutral background colors.',
    })
  }
  return violations
}

/**
 * checkTailwindConfig checks radius, panel-height, dark-ramp, surface-color, and
 * ink-color token definitions. Missing blocks create no diagnostics because Tailwind
 * may inherit defaults; present surface, ink, and maxHeight entries must reference
 * CSS variables, and the dark color ramp must not reintroduce the retired 950 shade.
 */
export function checkTailwindConfig(text) {
  const source = maskComments(text, parseSource(text, 'tailwind.config.js').comments)
  const violations = []
  const block = source.match(/borderRadius\s*:\s*\{([\s\S]*?)\}/)
  if (block) {
    const legacyKey = block[1].match(
      /(?:^|[\s,])(?:sm|md|lg|xl|DEFAULT|['"]?2xl['"]?|['"]?3xl['"]?|['"]?4xl['"]?)\s*:/,
    )
    if (legacyKey)
      violations.push({
        ruleId: 'legacy-radius-key',
        ...sourceLocation(text, block.index),
        message: 'Tailwind radius definitions must use semantic keys.',
      })
  }
  const maxHeight = source.match(/maxHeight\s*:\s*\{([\s\S]*?)\}/)
  if (maxHeight) {
    for (const pair of maxHeight[1].matchAll(/(['"]?[\w-]+['"]?)\s*:\s*([^,]+)/g)) {
      const value = pair[2].trim().replace(/^['"]|['"]$/g, '')
      if (value.startsWith('var(')) continue
      violations.push({
        ruleId: 'literal-max-height-key',
        ...sourceLocation(text, maxHeight.index),
        message: 'Tailwind maxHeight entries must reference shared CSS variables.',
      })
    }
  }
  const surface = source.match(/\bsurface\s*:\s*\{([\s\S]*?)\}/)
  if (surface) {
    for (const pair of surface[1].matchAll(/(['"]?[\w-]+['"]?)\s*:\s*([^,\n}]+)/g)) {
      const value = pair[2].trim().replace(/^['"]|['"]$/g, '')
      if (/var\(--surface-/.test(value)) continue
      violations.push({
        ruleId: 'literal-surface-color-key',
        ...sourceLocation(text, surface.index),
        message: 'Tailwind surface entries must reference shared --surface-* CSS variables.',
      })
    }
  }
  const ink = source.match(/\bink\s*:\s*\{([\s\S]*?)\}/)
  if (ink) {
    for (const pair of ink[1].matchAll(/(['"]?[\w-]+['"]?)\s*:\s*([^,\n}]+)/g)) {
      const value = pair[2].trim().replace(/^['"]|['"]$/g, '')
      if (/var\(--ink-/.test(value)) continue
      violations.push({
        ruleId: 'literal-ink-color-key',
        ...sourceLocation(text, ink.index),
        message: 'Tailwind ink entries must reference shared --ink-* CSS variables.',
      })
    }
  }
  const darkBlock = source.match(/\bcolors\s*:\s*\{[\s\S]*?\bdark\s*:\s*\{([\s\S]*?)\}/)
  if (darkBlock) {
    const retired = darkBlock[1].match(/(?:^|[\s,])['"]?950['"]?\s*:/)
    if (retired)
      violations.push({
        ruleId: 'legacy-dark-950-key',
        ...sourceLocation(text, darkBlock.index),
        message: 'Tailwind colors.dark must omit the retired 950 shade.',
      })
  }
  return violations
}

/** runUI checks source tokens and the shared Tailwind definitions. */
function runUI() {
  const files = collectSourceFiles(join(frontendRoot, 'src')).filter(
    (file) => !file.startsWith(join(frontendRoot, 'src/i18n/')),
  )
  files.push(join(frontendRoot, 'index.html'))
  const sourceStatus = runSourceCheck('check:ui', checkUI, files)
  const configPath = join(frontendRoot, 'tailwind.config.js')
  const configIssues = checkTailwindConfig(readFileSync(configPath, 'utf8'))
  for (const issue of configIssues)
    console.error(`tailwind.config.js:${issue.line}:${issue.column} ${issue.message}`)
  return sourceStatus || (configIssues.length ? 1 : 0)
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  process.exitCode = runUI()
}
