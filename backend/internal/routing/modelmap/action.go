package modelmap

// action.go checks whether a model matches any configured whitelist pattern.

// MatchesAny reports whether any configured exact or trailing-wildcard pattern
// matches model. Empty lists match nothing; the literal star pattern matches
// every string through the shared pattern matcher.
func MatchesAny(model string, whitelist []string) bool {
	for _, pattern := range whitelist {
		if Matches(pattern, model) {
			return true
		}
	}
	return false
}
