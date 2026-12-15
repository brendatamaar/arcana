package netpolicy

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"testing"
)

type stubResolver struct {
	ips []netip.Addr
	err error
}

func (r stubResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return r.ips, r.err
}

func checkCanonicalHost(t *testing.T, raw, out string) {
	t.Helper()
	if len(out) == 0 || len(out) > 253 {
		t.Errorf("Host(%q) = %q: length %d out of [1,253]", raw, out, len(out))
	}
	if out != strings.ToLower(out) {
		t.Errorf("Host(%q) = %q: not lowercase", raw, out)
	}
	if strings.HasSuffix(out, ".") || strings.HasPrefix(out, ".") || strings.Contains(out, "..") {
		t.Errorf("Host(%q) = %q: invalid dots", raw, out)
	}
	if _, err := netip.ParseAddr(out); err == nil {
		t.Errorf("Host(%q) = %q: IP literal accepted", raw, out)
	}
	for _, label := range strings.Split(out, ".") {
		if len(label) == 0 || len(label) > 63 {
			t.Errorf("Host(%q) = %q: label %q length %d out of [1,63]", raw, out, label, len(label))
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			t.Errorf("Host(%q) = %q: label %q starts/ends with '-'", raw, out, label)
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				t.Errorf("Host(%q) = %q: invalid char %q in label %q", raw, out, c, label)
			}
		}
	}
	// Idempotence: Host(Host(x)) == Host(x).
	out2, err := Host(out)
	if err != nil || out2 != out {
		t.Errorf("Host not idempotent: Host(%q)=%q, Host(%q)=(%q, %v)", raw, out, out, out2, err)
	}
}

func TestAudit_Host_Properties(t *testing.T) {
	mustReject := []string{
		"",
		".",
		"..",
		"a..b",
		"example.com..",
		".example.com",
		"*.example.com",
		"-a.example.com",
		"a-.example.com",
		"1.2.3.4",
		"127.0.0.1",
		"::1",
		"[::1]",
		"example.com:443",
		"https://example.com",
		"ex ample.com",
		"bücher.example",
		strings.Repeat("a", 64) + ".com",
		strings.Repeat("a.", 127) + "a", // 255 bytes > 253
	}
	for _, raw := range mustReject {
		if out, err := Host(raw); err == nil {
			t.Errorf("Host(%q) unexpectedly accepted as %q", raw, out)
		}
	}

	// Exact 63-char label and 253-char host boundaries.
	label63 := strings.Repeat("a", 63)
	if out, err := Host(label63 + ".com"); err != nil {
		t.Errorf("Host(63-char label) rejected: %v", err)
	} else {
		checkCanonicalHost(t, label63+".com", out)
	}
	host253 := label63 + "." + label63 + "." + label63 + "." + strings.Repeat("b", 61)
	if len(host253) != 253 {
		t.Fatalf("test setup error: len=%d", len(host253))
	}
	if out, err := Host(host253); err != nil {
		t.Errorf("Host(253 chars) rejected: %v", err)
	} else {
		checkCanonicalHost(t, host253, out)
	}
	if out, err := Host(host253 + "b"); err == nil {
		t.Errorf("Host(254 chars) unexpectedly accepted as %q", out)
	}

	// Case and trailing-dot invariance.
	for _, pair := range [][2]string{
		{"EXAMPLE.COM", "example.com"},
		{"Example.Com.", "example.com"},
		{"api.GitHub.com.", "api.github.com"},
		{"xn--bcher-kva.example.", "xn--bcher-kva.example"},
	} {
		out, err := Host(pair[0])
		if err != nil || out != pair[1] {
			t.Errorf("Host(%q) = (%q, %v), want (%q, nil)", pair[0], out, err, pair[1])
		} else {
			checkCanonicalHost(t, pair[0], out)
		}
	}
}

func FuzzAudit_Host(f *testing.F) {
	for _, s := range []string{"example.com", "EXAMPLE.COM.", "1.2.3.4", "*.a.com", "", "a-b.c1.org", "a..b"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		out, err := Host(raw)
		if err != nil {
			return
		}
		checkCanonicalHost(t, raw, out)
	})
}

func TestAudit_ProxyTarget_Properties(t *testing.T) {
	ctx := context.Background()
	pol := Policy{Allow: []string{"api.example.com"}}
	pubIP := netip.MustParseAddr("93.184.216.34")
	privIP := netip.MustParseAddr("10.0.0.5")
	metaIP := netip.MustParseAddr("169.254.169.254")
	v4MappedLoopback := netip.MustParseAddr("::ffff:127.0.0.1")

	makeProxy := func(ips []netip.Addr, lookupErr error) (*Proxy, *string) {
		var dialled string
		p := NewProxy(stubResolver{ips: ips, err: lookupErr}, "test-token")
		p.dial = func(_ context.Context, _, addr string) (net.Conn, error) {
			dialled = addr
			c1, c2 := net.Pipe()
			_ = c2.Close()
			return c1, nil
		}
		return p, &dialled
	}

	// 1. Exact host match + allowed ports (80, 443) + public IP -> allowed, dials resolved IP directly.
	for _, port := range []string{"80", "443"} {
		p, dialled := makeProxy([]netip.Addr{pubIP}, nil)
		conn, err := p.target(ctx, "API.EXAMPLE.COM.", port, pol)
		if err != nil {
			t.Fatalf("expected allow for port %s, got err=%v", port, err)
		}
		_ = conn.Close()
		wantAddr := net.JoinHostPort(pubIP.String(), port)
		if *dialled != wantAddr {
			t.Errorf("Proxy.target dialled %q, want resolved IP %q (DNS rebinding check)", *dialled, wantAddr)
		}
	}

	// 2. Non-80/443 ports MUST be denied.
	for _, port := range []int{0, 22, 53, 79, 81, 442, 444, 8080, 8443, 65535} {
		p, dialled := makeProxy([]netip.Addr{pubIP}, nil)
		if conn, err := p.target(ctx, "api.example.com", strconv.Itoa(port), pol); err == nil {
			_ = conn.Close()
			t.Errorf("port %d unexpectedly allowed", port)
		}
		if *dialled != "" {
			t.Errorf("dial called for denied port %d", port)
		}
	}
	for _, badPort := range []string{"", "https", "-1", "80 ", "080"} {
		p, _ := makeProxy([]netip.Addr{pubIP}, nil)
		if conn, err := p.target(ctx, "api.example.com", badPort, pol); err == nil {
			_ = conn.Close()
			t.Errorf("bad port %q unexpectedly allowed", badPort)
		}
	}

	// 3. Subdomain and non-allowlisted host MUST be denied.
	for _, h := range []string{"sub.api.example.com", "example.com", "evil.com", "93.184.216.34"} {
		p, dialled := makeProxy([]netip.Addr{pubIP}, nil)
		if conn, err := p.target(ctx, h, "443", pol); err == nil {
			_ = conn.Close()
			t.Errorf("host %q unexpectedly allowed", h)
		}
		if *dialled != "" {
			t.Errorf("dial called for denied host %q", h)
		}
	}

	// 4. DNS failures, empty list, >64 IPs, or ANY non-public IP in mixed response MUST be denied.
	badDNS := []struct {
		name string
		ips  []netip.Addr
		err  error
	}{
		{"lookup_error", nil, errors.New("nxdomain")},
		{"empty", nil, nil},
		{"mixed_public_and_private", []netip.Addr{pubIP, privIP}, nil},
		{"mixed_public_and_metadata", []netip.Addr{pubIP, metaIP}, nil},
		{"v4_mapped_loopback", []netip.Addr{v4MappedLoopback}, nil},
		{"too_many_ips_65", func() []netip.Addr {
			out := make([]netip.Addr, 65)
			for i := range out {
				out[i] = pubIP
			}
			return out
		}(), nil},
	}
	for _, tc := range badDNS {
		p, dialled := makeProxy(tc.ips, tc.err)
		if conn, err := p.target(ctx, "api.example.com", "443", pol); err == nil {
			_ = conn.Close()
			t.Errorf("DNS case %s unexpectedly allowed", tc.name)
		}
		if *dialled != "" {
			t.Errorf("dial called for denied DNS case %s", tc.name)
		}
	}
}
