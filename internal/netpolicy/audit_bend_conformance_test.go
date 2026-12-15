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
func TestAudit_BendConformance_PublicIPs(t *testing.T) {
	f, err := os.Open(filepath.Join("..", "..", "specs", "bend", "vectors.txt"))
	if err != nil {
		t.Fatalf("open specs/bend/vectors.txt: %v", err)
	}
	defer func() { _ = f.Close() }()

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
