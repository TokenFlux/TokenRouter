// featureFlags.ts provides a single predicate for resolving optional feature
// availability from loaded public settings while making fail-open vs fail-close
// semantics explicit when settings are unloaded or omit a flag.

// ResolveFeatureEnabledOptions selects how missing or unloaded flags are resolved.
export interface ResolveFeatureEnabledOptions {
  loaded: boolean // Whether the backing settings snapshot has finished loading.
  defaultWhenUnloaded: boolean // Result returned while settings are unavailable.
  defaultWhenOmitted?: boolean // Optional override when loaded settings omit the flag.
}

// resolveFeatureEnabled evaluates one optional boolean flag against its loading state.
// Unloaded settings yield defaultWhenUnloaded; explicit booleans take precedence once
// loaded; omitted or null values fall back to defaultWhenOmitted or defaultWhenUnloaded.
export function resolveFeatureEnabled(
  flag: boolean | null | undefined,
  options: ResolveFeatureEnabledOptions,
): boolean {
  if (!options.loaded) {
    return options.defaultWhenUnloaded
  }
  if (typeof flag === 'boolean') {
    return flag
  }
  return options.defaultWhenOmitted ?? options.defaultWhenUnloaded
}
