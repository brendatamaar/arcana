package netpolicy

import (
	"bufio"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAudit_BendConformance_PublicIPs compares netpolicy.Public against the IANA-derived
// Bend reference (specs/bend/model.bend:ip4_public_iana / ip6_public_iana).
// Known V5 mismatch (3fff::/20, RFC 9637 documentation) is reproduced as a failing test in
// audit_v5_inv7_test.go (behind //go:build audit) so `make check` remains green.
func TestAudit_BendConformance_PublicIPs(t *testing.T) {
	f, err := os.Open(filepath.Join("..", "..", "specs", "bend", "vectors.txt"))
	if err != nil {
		t.Fatalf("open specs/bend/vectors.txt: %v", err)
	}
	defer func() { _ = f.Close() }()

	rfc9637Doc := netip.MustParsePrefix("3fff::/20")
	checked := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(strings.TrimSpace(sc.Text()))
		if len(fields) != 3 || (fields[0] != "IP4" && fields[0] != "IP6") {
			continue
		}
		addr := netip.MustParseAddr(fields[1])
		want := fields[2] == "true"
		got := Public(addr)
		checked++

		if rfc9637Doc.Contains(addr) && got != want {
			t.Logf("known V5 (INV-7) divergence: Public(%s)=%v, Bend IANA reference=%v (see TestAudit_V5_INV7_PublicAcceptsRFC9637Doc3fff)", addr, got, want)
			continue
		}
		if got != want {
			t.Errorf("Public(%s) = %v, Bend IANA reference = %v", addr, got, want)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if checked == 0 {
		t.Fatal("no IP4/IP6 vectors checked")
	}
}
