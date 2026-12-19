package ipmatch

import (
	"net"
	"testing"
)

// TestCompiledRulesPreserveInvalidPatternCount compiles invalid, trimmed IPv4,
// and IPv6 CIDR patterns. Invalid entries must retain their supplied count,
// compiled entries must match, and the single-pattern helper must reject
// whitespace.
func TestCompiledRulesPreserveInvalidPatternCount(t *testing.T) {
	rules := CompileIPRules([]string{"invalid", ""})
	if rules.PatternCount != 2 || MatchesCompiledRules(net.ParseIP("203.0.113.2"), rules) {
		t.Fatal("invalid patterns must remain present without matching an address")
	}
	rules = CompileIPRules([]string{"2001:db8::/32", " 203.0.113.2 "})
	if !MatchesCompiledRules(net.ParseIP("2001:db8::1"), rules) || !MatchesCompiledRules(net.ParseIP("203.0.113.2"), rules) {
		t.Fatal("compiled IPv4/IPv6 rules must match")
	}
	if MatchesPattern("203.0.113.2", " 203.0.113.2 ") {
		t.Fatal("single-pattern helper must retain its existing strict input behavior")
	}
}

// TestIsPublicUnicastAndIsNonPublic checks nil/invalid inputs, public IPv4/IPv6
// addresses, IPv4-mapped IPv6 unmapping, and every rejected reserved, private,
// loopback, link-local, multicast, unspecified, and transition prefix.
func TestIsPublicUnicastAndIsNonPublic(t *testing.T) {
	if IsPublicUnicast(nil) || !IsNonPublic(nil) {
		t.Fatal("nil IP must be rejected as non-public")
	}
	if IsPublicUnicast(net.IP{1, 2, 3}) || !IsNonPublic(net.IP{1, 2, 3}) {
		t.Fatal("malformed IP slice must be rejected as non-public")
	}

	publicAddrs := []string{
		"1.1.1.1",
		"8.8.8.8",
		"93.184.216.34",
		"100.63.255.255",
		"100.128.0.0",
		"192.0.1.1",
		"198.17.255.255",
		"198.20.0.0",
		"2606:4700:4700::1111",
		"2001:4860:4860::8888",
		"2001:db9::1",
		"64:ff9b:2::1",
		"::ffff:1.1.1.1",
		"::ffff:8.8.8.8",
	}
	for _, raw := range publicAddrs {
		ip := net.ParseIP(raw)
		if !IsPublicUnicast(ip) || IsNonPublic(ip) {
			t.Errorf("expected %s to be public unicast", raw)
		}
	}

	nonPublicAddrs := []string{
		"0.0.0.0",
		"0.1.2.3",
		"10.0.0.1",
		"100.64.0.0",
		"100.64.0.1",
		"100.127.255.255",
		"127.0.0.1",
		"169.254.169.254",
		"172.16.0.1",
		"192.0.0.1",
		"192.0.2.1",
		"192.168.1.1",
		"198.18.0.0",
		"198.19.255.255",
		"198.51.100.1",
		"203.0.113.1",
		"224.0.0.1",
		"240.0.0.1",
		"255.255.255.255",
		"::",
		"::1",
		"::2",
		"100::1",
		"192.88.99.1",
		"2001::1",
		"2001:2::1",
		"2001:db8::1",
		"2002:0101:0101::1",
		"64:ff9b::1",
		"64:ff9b:1::1",
		"fc00::1",
		"fd12::1",
		"fe80::1",
		"fec0::1",
		"ff01::1",
		"ff02::1",
		"ff0e::1",
		"::ffff:0.0.0.1",
		"::ffff:10.0.0.1",
		"::ffff:100.64.0.1",
		"::ffff:127.0.0.1",
		"::ffff:169.254.169.254",
		"::ffff:192.0.2.1",
		"::ffff:198.18.0.1",
		"::ffff:203.0.113.1",
		"::ffff:240.0.0.1",
		"::ffff:255.255.255.255",
	}
	for _, raw := range nonPublicAddrs {
		ip := net.ParseIP(raw)
		if IsPublicUnicast(ip) || !IsNonPublic(ip) {
			t.Errorf("expected %s to be rejected as non-public", raw)
		}
	}
}
