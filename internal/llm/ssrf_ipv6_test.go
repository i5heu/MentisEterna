package llm

import (
	"net"
	"testing"
)

// TestIsPublicIPRefusesIPv6TransitionRanges pins the audit A.7 residual
// vectors: 6to4, Teredo and NAT64 addresses embed or tunnel IPv4 (including
// loopback and RFC1918) while net.IP's generic checks classify them as
// global unicast, so IsPublicIP must refuse the transition prefixes
// outright. Without this test a regression that drops one prefix silently
// re-opens the SSRF bypass for llm, rss and mastodon guards alike.
func TestIsPublicIPRefusesIPv6TransitionRanges(t *testing.T) {
	cases := map[string]struct {
		ip   string
		want bool
	}{
		// 6to4 2002::/16 embeds the IPv4 in bits 16..48: 2002:7f00:1:: is
		// 127.0.0.1 and 2002:a9fe:a9fe:: is 169.254.169.254 (cloud metadata).
		"6to4 embeds loopback 127.0.0.1":           {ip: "2002:7f00:1::", want: false},
		"6to4 embeds link-local metadata IP":       {ip: "2002:a9fe:a9fe::", want: false},
		"6to4 embeds RFC1918 10.0.0.5":             {ip: "2002:a00:5::", want: false},
		"6to4 arbitrary host still refused":        {ip: "2002::1", want: false},
		"Teredo 2001::/32 refused":                 {ip: "2001:0::1", want: false},
		"Teredo with obfuscated v4 refused":        {ip: "2001:0:5ef5:79fb::1", want: false},
		"NAT64 well-known prefix embeds 127.0.0.1": {ip: "64:ff9b::7f00:1", want: false},
		"NAT64 well-known prefix embeds 10.0.0.5":  {ip: "64:ff9b::a00:5", want: false},
		"NAT64 well-known prefix arbitrary":        {ip: "64:ff9b::808:808", want: false},
		"NAT64 local-use prefix 64:ff9b:1::/48":    {ip: "64:ff9b:1::7f00:1", want: false},
		// Neighbours of the refused prefixes must stay allowed: the refusal
		// is prefix-scoped, not a ban on all of 2001::/16 or 64:ff9b::/32.
		"public IPv6 outside transition ranges": {ip: "2606:4700::1111", want: true},
		"public IPv6 2001:4860:: (Google DNS)":  {ip: "2001:4860:4860::8888", want: true},
		"2001:db8:: documentation still public": {ip: "2001:db8::1", want: true},
		"IPv4 public unchanged":                 {ip: "8.8.8.8", want: true},
		"IPv4 loopback still refused":           {ip: "127.0.0.1", want: false},
		"v4-mapped loopback still refused":      {ip: "::ffff:127.0.0.1", want: false},
	}
	for name, tc := range cases {
		// Map iteration order is randomized on purpose: the refusal list is
		// package state and no case may depend on another case having run.
		t.Run(name, func(t *testing.T) {
			ip := net.ParseIP(tc.ip)
			if ip == nil {
				t.Fatalf("ParseIP(%q) failed", tc.ip)
			}
			if got := IsPublicIP(ip); got != tc.want {
				t.Errorf("IsPublicIP(%s) = %v, want %v", tc.ip, got, tc.want)
			}
		})
	}
}
