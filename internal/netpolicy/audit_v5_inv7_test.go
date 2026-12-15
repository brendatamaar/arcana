//go:build audit

package netpolicy

import (
	"net/netip"
	"testing"
)

// V5 (INV-7, Severity: Low): IANA IPv6 Special-Purpose Address Registry (read 2026-12-15)
// designates 3fff::/20 (RFC 9637 Documentation) as Globally Reachable = False, yet
// netpolicy.Public currently accepts it because it lies inside 2000::/3 and is not in the blocklist.
func TestAudit_V5_INV7_PublicAcceptsRFC9637Doc3fff(t *testing.T) {
	for _, raw := range []string{"3fff::", "3fff::1", "3fff:0fff:ffff:ffff:ffff:ffff:ffff:ffff"} {
		ip := netip.MustParseAddr(raw)
		if Public(ip) {
			t.Errorf("V5 (INV-7) VIOLATED: Public(%s) = true, want false (RFC 9637 3fff::/20 is IANA Globally Reachable = False)", raw)
		}
	}
}
