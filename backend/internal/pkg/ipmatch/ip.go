package ipmatch

import (
	"net"
	"slices"
	"strings"
)

// ip.go compiles IP access rules and matches client addresses against
// addresses or networks.
// An API-key allowlist can be configured yet contain no valid IP patterns.
// Compilation retains the original pattern count while storing only
// successfully parsed addresses and CIDRs, so
// apikey.CheckIPRestrictionWithCompiledRules can require a match whenever the
// configured count is positive. An absent allowlist therefore differs from an
// invalid configured allowlist.
//
// Compiled matching reuses parsed values and compares addresses using net.IP
// equality. Single-pattern matching and validation parse their inputs as
// supplied, while CompileIPRules trims each pattern. NormalizeIP separately
// handles whitespace and a removable host:port suffix; callers choose that
// normalization before checking restrictions.

// nonPublicUnicastCIDRs lists shared, reserved, documentation, benchmark,
// discard, broadcast, and transition prefixes that are not globally routable
// public unicast space even though net.IP.IsPrivate does not reject them.
var nonPublicUnicastCIDRs = mustParseCIDRs(
	"0.0.0.0/8",
	"100.64.0.0/10",
	"192.0.0.0/24",
	"192.0.2.0/24",
	"192.88.99.0/24", // deprecated 6to4 relay anycast (RFC 7526)
	"198.18.0.0/15",
	"198.51.100.0/24",
	"203.0.113.0/24",
	"240.0.0.0/4",
	"255.255.255.255/32",
	"::/96", // unspecified, loopback, deprecated IPv4-compatible
	"100::/64",
	"2001::/32",   // Teredo tunneling (RFC 4380)
	"2001:2::/48", // benchmarking (RFC 5180)
	"2001:db8::/32",
	"2002::/16",
	"64:ff9b::/96",
	"64:ff9b:1::/48",
	"fec0::/10", // deprecated site-local (RFC 3879)
)

// CompiledIPRules stores parsed IP and CIDR rules. PatternCount distinguishes
// an empty rule set from one whose input patterns were all invalid.
type CompiledIPRules struct {
	// CIDRs and IPs contain valid parsed rules, while PatternCount records all
	// supplied patterns. API-key allowlist checks require a match when this count
	// is positive, including when both parsed collections are empty.
	CIDRs        []*net.IPNet // parsed network ranges
	IPs          []net.IP     // parsed exact addresses
	PatternCount int          // original supplied pattern count
}

// CompileIPRules builds reusable matching rules while retaining the count of
// every supplied pattern. Empty or invalid entries contribute to PatternCount
// but contribute no match, so API-key allowlist evaluation can distinguish
// absence from invalid configuration.
//
// Each valid address or CIDR is parsed into storage owned by the result.
// Pattern whitespace is trimmed before parsing, and no validation error is
// returned. Callers treat the result as immutable while sharing it with
// restriction checks.
func CompileIPRules(patterns []string) *CompiledIPRules {
	compiled := &CompiledIPRules{
		CIDRs:        make([]*net.IPNet, 0, len(patterns)),
		IPs:          make([]net.IP, 0, len(patterns)),
		PatternCount: len(patterns),
	}
	// Skip unusable matching values while keeping their configured count. An
	// all-invalid allowlist must remain distinguishable from an omitted allowlist.
	for _, pattern := range patterns {
		normalized := strings.TrimSpace(pattern)
		if normalized == "" {
			continue
		}
		if strings.Contains(normalized, "/") {
			_, cidr, err := net.ParseCIDR(normalized)
			if err != nil || cidr == nil {
				continue
			}
			compiled.CIDRs = append(compiled.CIDRs, cidr)
			continue
		}
		parsedIP := net.ParseIP(normalized)
		if parsedIP == nil {
			continue
		}
		compiled.IPs = append(compiled.IPs, parsedIP)
	}
	return compiled
}

// MatchesCompiledRules reports whether parsedIP matches any parsed address or
// CIDR in rules. Nil inputs return false, and callers supply compiled entries
// whose CIDR pointers remain valid.
func MatchesCompiledRules(parsedIP net.IP, rules *CompiledIPRules) bool {
	if parsedIP == nil || rules == nil {
		return false
	}
	for _, cidr := range rules.CIDRs {
		if cidr.Contains(parsedIP) {
			return true
		}
	}
	return slices.ContainsFunc(rules.IPs, parsedIP.Equal)
}

// MatchesPattern reports whether clientIP matches an exact address or CIDR
// pattern. Both inputs are parsed as supplied, so surrounding whitespace or an
// invalid address or pattern produces false.
func MatchesPattern(clientIP, pattern string) bool {
	ip := net.ParseIP(clientIP)
	if ip == nil {
		return false
	}

	if strings.Contains(pattern, "/") {
		// Invalid CIDR text cannot establish a match. Return false so restriction
		// callers decide admission using their allowlist or denylist policy.
		_, cidr, err := net.ParseCIDR(pattern)
		if err != nil {
			return false
		}
		return cidr.Contains(ip)
	}

	patternIP := net.ParseIP(pattern)
	if patternIP == nil {
		return false
	}
	return ip.Equal(patternIP)
}

// ValidateIPPattern reports whether the supplied text parses as an address or
// CIDR.
func ValidateIPPattern(pattern string) bool {
	if strings.Contains(pattern, "/") {
		_, _, err := net.ParseCIDR(pattern)
		return err == nil
	}
	return net.ParseIP(pattern) != nil
}

// ValidateIPPatterns returns invalid input patterns in their supplied order
// without trimming. It returns nil when every pattern is valid, including when
// the input list is empty.
func ValidateIPPatterns(patterns []string) []string {
	var invalid []string
	for _, p := range patterns {
		if !ValidateIPPattern(p) {
			invalid = append(invalid, p)
		}
	}
	return invalid
}

// NormalizeIP trims whitespace and returns the host when net.SplitHostPort
// accepts the input. Addresses that lack a separable port retain their trimmed
// text, including malformed strings for later validation.
func NormalizeIP(ip string) string {
	ip = strings.TrimSpace(ip)
	// A separable host:port value comes from transport addressing. Remove its port
	// before address parsing, while retaining other trimmed text for caller validation.
	if host, _, err := net.SplitHostPort(ip); err == nil {
		return host
	}
	return ip
}

// IsPublicUnicast reports whether ip is a valid, globally routable public
// unicast address. IPv4-mapped IPv6 addresses are unmapped via To4 before
// checking. Nil or malformed slices, private, loopback, link-local, multicast,
// unspecified, broadcast, CGNAT, documentation, benchmarking, discard,
// transition (6to4/NAT64), and reserved ranges return false.
func IsPublicUnicast(ip net.IP) bool {
	if len(ip) != net.IPv4len && len(ip) != net.IPv6len {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if !ip.IsGlobalUnicast() ||
		ip.IsPrivate() ||
		ip.IsLoopback() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsUnspecified() {
		return false
	}
	for _, cidr := range nonPublicUnicastCIDRs {
		if cidr.Contains(ip) {
			return false
		}
	}
	return true
}

// IsNonPublic reports whether ip is nil, invalid, or outside the public unicast
// address space defined by IsPublicUnicast.
func IsNonPublic(ip net.IP) bool {
	return !IsPublicUnicast(ip)
}

// mustParseCIDRs parses fixed package CIDR literals at initialization and
// panics if any literal is malformed.
func mustParseCIDRs(patterns ...string) []*net.IPNet {
	out := make([]*net.IPNet, 0, len(patterns))
	for _, pattern := range patterns {
		_, cidr, err := net.ParseCIDR(pattern)
		if err != nil {
			panic("invalid ipmatch CIDR literal " + pattern + ": " + err.Error())
		}
		out = append(out, cidr)
	}
	return out
}
