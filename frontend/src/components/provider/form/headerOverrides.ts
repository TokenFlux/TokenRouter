// headerOverrides.ts validates, imports, exports, and stores provider
// request-header overrides and dynamic {{...}} template placeholders. The
// editor represents headers as ordered rows, while credentials store a
// name-to-value object. Validation reports the first row error before the entry
// limit, normalizes inner placeholder whitespace, and lowercases header names.
//
// Import and export have different purposes. JSON import accepts scalar values
// and exposes them as editable strings; export keeps the entered name casing
// for copying while canonicalizing valid template placeholders. Credential
// construction uses normalized names and depends on callers validating first.
// Edit-mode disabling removes both stored fields, while disabled creation
// leaves the supplied draft untouched.

// HEADER_OVERRIDE_ENABLED_CREDENTIAL_KEY names the credential flag read when
// deciding whether configured overrides apply.
export const HEADER_OVERRIDE_ENABLED_CREDENTIAL_KEY = 'header_override_enabled'

// HEADER_OVERRIDES_CREDENTIAL_KEY names the credential object whose entries
// contain the configured outbound header overrides.
export const HEADER_OVERRIDES_CREDENTIAL_KEY = 'header_overrides'

// HeaderOverrideRow represents one editable name and value pair in provider
// forms.
export interface HeaderOverrideRow {
  name: string // Entered header name.
  value: string // Entered header value or template.
}

// HeaderTemplateVariableItem describes one selectable dynamic placeholder in
// the provider header variable menu.
export interface HeaderTemplateVariableItem {
  key: string // Canonical variable name inside double braces.
  token: string // Literal {{variable}} insertion token.
  labelKey: string // Locale suffix under admin.providers.headerOverride.variables.items.
}

// HeaderTemplateVariableGroup groups related template placeholders under one
// localized section heading in the variable picker.
export interface HeaderTemplateVariableGroup {
  id: 'user' | 'credential' | 'request' // Stable section identifier.
  titleKey: string // Locale suffix under admin.providers.headerOverride.variables.groups.
  items: readonly HeaderTemplateVariableItem[] // Ordered variables in this section.
}

// HEADER_OVERRIDE_VALIDATION_ERROR enumerates row validation failure keys
// mapped under admin.providers.headerOverride.<key>.
export type HeaderOverrideValidationError =
  | 'invalidName'
  | 'blockedName'
  | 'duplicateName'
  | 'invalidValue'
  | 'invalidTemplate'
  | 'tooManyEntries'

// createTemplateVar constructs one canonical variable descriptor so token
// spelling and locale lookup keys stay aligned across groups.
function createTemplateVar(key: string, labelKey: string): HeaderTemplateVariableItem {
  return {
    key,
    token: `{{${key}}}`,
    labelKey,
  }
}

// HEADER_TEMPLATE_VARIABLE_GROUPS defines the 20 built-in request variables
// accepted by backend egress validation, grouped for the quick-insert picker.
export const HEADER_TEMPLATE_VARIABLE_GROUPS: readonly HeaderTemplateVariableGroup[] = [
  {
    id: 'user',
    titleKey: 'user',
    items: [
      createTemplateVar('user.id', 'userId'),
      createTemplateVar('user.hash', 'userHash'),
      createTemplateVar('user.username', 'userUsername'),
      createTemplateVar('user.email', 'userEmail'),
      createTemplateVar('payer.id', 'payerId'),
      createTemplateVar('payer.hash', 'payerHash'),
      createTemplateVar('team.id', 'teamId'),
      createTemplateVar('team.hash', 'teamHash'),
      createTemplateVar('team.name', 'teamName'),
    ],
  },
  {
    id: 'credential',
    titleKey: 'credential',
    items: [
      createTemplateVar('api_key.id', 'apiKeyId'),
      createTemplateVar('api_key.hash', 'apiKeyHash'),
      createTemplateVar('api_key.name', 'apiKeyName'),
      createTemplateVar('group.id', 'groupId'),
      createTemplateVar('group.name', 'groupName'),
    ],
  },
  {
    id: 'request',
    titleKey: 'request',
    items: [
      createTemplateVar('request.id', 'requestId'),
      createTemplateVar('client.ip', 'clientIp'),
      createTemplateVar('model.requested', 'modelRequested'),
      createTemplateVar('model.upstream', 'modelUpstream'),
      createTemplateVar('provider.id', 'providerId'),
      createTemplateVar('provider.name', 'providerName'),
    ],
  },
]

// HEADER_TEMPLATE_ALLOWED_VARS indexes canonical variable keys for O(1)
// write-time validation matching backend egress rules.
const HEADER_TEMPLATE_ALLOWED_VARS = new Set(
  HEADER_TEMPLATE_VARIABLE_GROUPS.flatMap((group) => group.items.map((item) => item.key)),
)

// isHeaderOverrideCapable reports whether a platform and credential type
// support overrides. Grok accepts API keys and OAuth credentials; the listed
// API platforms accept API keys only.
export function isHeaderOverrideCapable(platform: string, type: string): boolean {
  if (
    platform === 'anthropic' ||
    platform === 'openai' ||
    platform === 'gemini' ||
    platform === 'kimi' ||
    platform === 'zhipu' ||
    platform === 'deepseek' ||
    platform === 'minimax' ||
    platform === 'jev' ||
    platform === 'opencode'
  ) {
    return type === 'apikey'
  }
  if (platform === 'grok') {
    return type === 'apikey' || type === 'oauth'
  }
  return false
}

// HEADER_OVERRIDE_BLOCKED_NAMES mirrors backend restrictions that reserve
// transport, authentication, session identity, and request-correlation headers.
const HEADER_OVERRIDE_BLOCKED_NAMES = new Set([
  'host',
  'content-length',
  'content-type',
  'transfer-encoding',
  'connection',
  'keep-alive',
  'proxy-authenticate',
  'proxy-authorization',
  'proxy-connection',
  'te',
  'trailer',
  'upgrade',
  'authorization',
  'x-api-key',
  'x-goog-api-key',
  'cookie',
  'accept-encoding',
  'sec-websocket-key',
  'sec-websocket-version',
  'sec-websocket-extensions',
  'sec-websocket-protocol',
  'sec-websocket-accept',
  'session_id',
  'conversation_id',
  'x-codex-turn-state',
  'x-codex-turn-metadata',
  'chatgpt-account-id',
  'x-claude-code-session-id',
  'x-client-request-id',
  'x-grok-conv-id',
])

// HEADER_NAME_PATTERN accepts the RFC 7230 token characters used for valid
// HTTP header names.
const HEADER_NAME_PATTERN = /^[!#$%&'*+\-.^_`|~0-9A-Za-z]+$/

// isValidHeaderOverrideName checks whether a name contains valid HTTP token
// characters.
function isValidHeaderOverrideName(name: string): boolean {
  return HEADER_NAME_PATTERN.test(name)
}

// HEADER_OVERRIDE_MAX_ENTRIES, HEADER_OVERRIDE_MAX_NAME_LENGTH, and
// HEADER_OVERRIDE_MAX_VALUE_LENGTH match the entry and size bounds enforced by
// backend header validation.
const HEADER_OVERRIDE_MAX_ENTRIES = 64
const HEADER_OVERRIDE_MAX_NAME_LENGTH = 200
const HEADER_OVERRIDE_MAX_VALUE_LENGTH = 8192

// HEADER_VALUE_INVALID_PATTERN rejects control characters that backend HTTP
// header validation cannot forward to providers.
// eslint-disable-next-line no-control-regex
const HEADER_VALUE_INVALID_PATTERN = /[\x00-\x08\x0a-\x1f\x7f]/

// HEADER_TEXT_ENCODER measures UTF-8 bytes so frontend value limits match
// the backend Go length check.
const HEADER_TEXT_ENCODER = new TextEncoder()

// utf8ByteLength returns the encoded byte count used by header validation.
function utf8ByteLength(value: string): number {
  return HEADER_TEXT_ENCODER.encode(value).length
}

// normalizeHeaderTemplateValue validates {{...}} placeholders in value and
// canonicalizes whitespace inside each placeholder. Text without "{{" returns
// unchanged, leaving standalone "}}" inside JSON literals intact; unclosed,
// nested, empty, or unknown placeholders return null.
export function normalizeHeaderTemplateValue(value: string): string | null {
  if (!value.includes('{{')) return value

  let out = ''
  let rest = value
  while (rest.length > 0) {
    const openIdx = rest.indexOf('{{')
    if (openIdx < 0) {
      out += rest
      break
    }
    out += rest.slice(0, openIdx)
    const afterOpen = rest.slice(openIdx + 2)
    const closeIdx = afterOpen.indexOf('}}')
    if (closeIdx < 0) return null
    const rawVar = afterOpen.slice(0, closeIdx)
    if (rawVar.includes('{{')) return null
    const varName = rawVar.trim()
    if (!varName || !HEADER_TEMPLATE_ALLOWED_VARS.has(varName)) return null
    out += `{{${varName}}}`
    rest = afterOpen.slice(closeIdx + 2)
  }
  return out
}

// validateHeaderOverrideRows returns the first validation error key, or null
// when every populated row is valid. Blank names with blank values are
// ignored. Names are trimmed, checked for syntax and reserved meanings, then
// checked for case-insensitive duplicates before values and template
// placeholders are validated.
//
// The entry-count limit is evaluated after row validation, so an invalid row
// wins over too many entries. Values are trimmed before checking control
// characters, UTF-8 byte length, and {{...}} variable names.
export function validateHeaderOverrideRows(
  rows: HeaderOverrideRow[],
): HeaderOverrideValidationError | null {
  const seen = new Set<string>()
  for (const row of rows) {
    const name = row.name.trim()
    const value = row.value.trim()
    if (!name) {
      if (value) return 'invalidName'
      continue
    }
    if (!isValidHeaderOverrideName(name) || name.length > HEADER_OVERRIDE_MAX_NAME_LENGTH) {
      return 'invalidName'
    }
    const lower = name.toLowerCase()
    if (HEADER_OVERRIDE_BLOCKED_NAMES.has(lower)) return 'blockedName'
    if (seen.has(lower)) return 'duplicateName'
    if (
      HEADER_VALUE_INVALID_PATTERN.test(value) ||
      utf8ByteLength(value) > HEADER_OVERRIDE_MAX_VALUE_LENGTH
    ) {
      return 'invalidValue'
    }
    if (value && normalizeHeaderTemplateValue(value) === null) {
      return 'invalidTemplate'
    }
    seen.add(lower)
  }
  if (seen.size > HEADER_OVERRIDE_MAX_ENTRIES) return 'tooManyEntries'
  return null
}

// buildHeaderOverridesObject converts rows into credential entries with
// lowercase names and trimmed, placeholder-normalized values. Empty names are
// skipped; callers validate first because duplicate normalized names overwrite
// earlier entries.
export function buildHeaderOverridesObject(rows: HeaderOverrideRow[]): Record<string, string> {
  const result: Record<string, string> = {}
  for (const row of rows) {
    const name = row.name.trim().toLowerCase()
    if (!name) continue
    const trimmed = row.value.trim()
    result[name] = normalizeHeaderTemplateValue(trimmed) ?? trimmed
  }
  return result
}

// splitHeaderOverridesObject converts a stored object into alphabetically
// ordered editable rows. Invalid containers produce an empty list, and
// entries with non-string values are excluded from the result.
export function splitHeaderOverridesObject(record: unknown): HeaderOverrideRow[] {
  if (!record || typeof record !== 'object' || Array.isArray(record)) return []
  return Object.entries(record as Record<string, unknown>)
    .filter(([, value]) => typeof value === 'string')
    .map(([name, value]) => ({ name, value: value as string }))
    .sort((a, b) => a.name.localeCompare(b.name))
}

// parseHeaderOverridesJson returns editable rows from a flat JSON object, or
// null for malformed input. String, number, and boolean values become
// trimmed strings; blank names are skipped before value validation.
export function parseHeaderOverridesJson(text: string): HeaderOverrideRow[] | null {
  let parsed: unknown
  try {
    parsed = JSON.parse(text)
  } catch {
    // Invalid JSON remains an import error so the editor can keep its
    // existing rows and show feedback.
    return null
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return null
  const rows: HeaderOverrideRow[] = []
  for (const [rawName, rawValue] of Object.entries(parsed as Record<string, unknown>)) {
    const name = rawName.trim()
    if (!name) continue
    if (
      typeof rawValue !== 'string' &&
      typeof rawValue !== 'number' &&
      typeof rawValue !== 'boolean'
    ) {
      return null
    }
    rows.push({ name, value: String(rawValue).trim() })
  }
  return rows.sort((a, b) => a.name.localeCompare(b.name))
}

// serializeHeaderOverrideRows produces indented JSON for copying or backing
// up configured overrides. It skips blank names, trims values, canonicalizes
// valid placeholders, and retains name casing; repeated names use the last row.
export function serializeHeaderOverrideRows(rows: HeaderOverrideRow[]): string {
  const record: Record<string, string> = {}
  for (const row of rows) {
    const name = row.name.trim()
    if (!name) continue
    const trimmed = row.value.trim()
    record[name] = normalizeHeaderTemplateValue(trimmed) ?? trimmed
  }
  return JSON.stringify(record, null, 2)
}

// applyHeaderOverride mutates a credential draft with the override toggle
// and converted rows. Disabling overrides deletes both fields in edit mode;
// create mode leaves them untouched when disabled.
export function applyHeaderOverride(
  credentials: Record<string, unknown>,
  enabled: boolean,
  rows: HeaderOverrideRow[],
  mode: 'create' | 'edit',
): void {
  if (enabled) {
    credentials[HEADER_OVERRIDE_ENABLED_CREDENTIAL_KEY] = true
    credentials[HEADER_OVERRIDES_CREDENTIAL_KEY] = buildHeaderOverridesObject(rows)
  } else if (mode === 'edit') {
    delete credentials[HEADER_OVERRIDE_ENABLED_CREDENTIAL_KEY]
    delete credentials[HEADER_OVERRIDES_CREDENTIAL_KEY]
  }
}
