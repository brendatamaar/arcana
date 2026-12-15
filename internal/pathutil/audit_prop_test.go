package pathutil

import (
	"path"
	"strings"
	"testing"
)

func TestAudit_Clean_Properties(t *testing.T) {
	roots := []string{"/workspace", "/tmp"}

	checkCleanInvariants := func(t *testing.T, raw string, roots []string) {
		t.Helper()
		out, err := Clean(raw, roots)
		if err != nil {
			return
		}
		// 1. Non-empty, absolute, no NUL, length <= 4096.
		if len(out) == 0 || out[0] != '/' {
			t.Errorf("Clean(%q) = %q: not absolute", raw, out)
		}
		if strings.ContainsRune(out, '\x00') {
			t.Errorf("Clean(%q) = %q: contains NUL", raw, out)
		}
		if len(out) > 4096 {
			t.Errorf("Clean(%q): len=%d > 4096", raw, len(out))
		}
		// 2. Canonical POSIX path (no "..", no "//", no trailing "/" unless root "/").
		if out != path.Clean(out) {
			t.Errorf("Clean(%q) = %q != path.Clean(%q)", raw, out, path.Clean(out))
		}
		// 3. Strict containment in at least one root (boundary-aware: /workspace2 is NOT inside /workspace).
		contained := false
		for _, r := range roots {
			cr := path.Clean(r)
			if cr == "/" || out == cr || strings.HasPrefix(out, cr+"/") {
				contained = true
				break
			}
		}
		if !contained {
			t.Errorf("Clean(%q) = %q: NOT contained in roots %v", raw, out, roots)
		}
		// 4. Idempotence: Clean(Clean(x)) == Clean(x).
		out2, err2 := Clean(out, roots)
		if err2 != nil || out2 != out {
			t.Errorf("Clean not idempotent: Clean(%q)=%q, Clean(%q)=(%q, %v)", raw, out, out, out2, err2)
		}
	}

	// Adversarial and boundary raw inputs.
	mustReject := []string{
		"",
		"relative/path",
		"..",
		"/workspace/../etc/passwd",
		"/workspace/../../etc/shadow",
		"/workspace2",
		"/workspace2/file",
		"/tmp_evil/file",
		"/etc/passwd",
		"/workspace/a\x00b",
		"/workspace/" + strings.Repeat("a", 4096), // > 4096 bytes total
	}
	for _, raw := range mustReject {
		if out, err := Clean(raw, roots); err == nil {
			t.Errorf("Clean(%q) unexpectedly succeeded with %q", raw, out)
		}
	}

	// Exact 4096-byte boundary vs 4097-byte boundary.
	exact4096 := "/workspace/" + strings.Repeat("a", 4096-len("/workspace/"))
	if len(exact4096) != 4096 {
		t.Fatalf("test setup error: len=%d", len(exact4096))
	}
	if out, err := Clean(exact4096, roots); err != nil || out != exact4096 {
		t.Errorf("Clean(4096 bytes) failed: out len=%d err=%v", len(out), err)
	}
	if out, err := Clean(exact4096+"a", roots); err == nil {
		t.Errorf("Clean(4097 bytes) unexpectedly succeeded: len=%d", len(out))
	}

	// Root list size boundaries: 0 roots, 16 roots, 17 roots.
	if _, err := Clean("/workspace/a", nil); err == nil {
		t.Errorf("Clean with 0 roots unexpectedly succeeded")
	}
	roots16 := make([]string, 16)
	for i := range roots16 {
		roots16[i] = "/r" + string(rune('a'+i))
	}
	if _, err := Clean("/ra/file", roots16); err != nil {
		t.Errorf("Clean with 16 roots failed: %v", err)
	}
	roots17 := append(append([]string{}, roots16...), "/rq")
	if _, err := Clean("/ra/file", roots17); err == nil {
		t.Errorf("Clean with 17 roots unexpectedly succeeded")
	}

	// Valid & edge raw inputs.
	samples := []string{
		"/workspace",
		"/workspace/",
		"/workspace/./a/../b",
		"/workspace//sub///file.txt",
		"/tmp",
		"/tmp/x",
		"/workspace/\xff", // raw non-UTF-8 bytes (POSIX allows non-UTF-8 bytes; check containment/idempotence)
	}
	for _, raw := range samples {
		checkCleanInvariants(t, raw, roots)
	}
}

func FuzzAudit_Clean(f *testing.F) {
	seeds := []string{
		"/workspace",
		"/workspace/a/b",
		"/workspace/../etc/passwd",
		"/workspace2/a",
		"/workspace/a\x00b",
		"relative",
		"",
		"/tmp/./x/../y",
	}
	for _, s := range seeds {
		f.Add(s)
	}
	roots := []string{"/workspace", "/tmp"}
	f.Fuzz(func(t *testing.T, raw string) {
		out, err := Clean(raw, roots)
		if err != nil {
			return
		}
		if len(out) > 4096 || strings.ContainsRune(out, '\x00') || out != path.Clean(out) {
			t.Fatalf("Clean(%q) = %q violates canonical/bounds invariants", raw, out)
		}
		if out != "/workspace" && !strings.HasPrefix(out, "/workspace/") &&
			out != "/tmp" && !strings.HasPrefix(out, "/tmp/") {
			t.Fatalf("Clean(%q) = %q escaped roots %v", raw, out, roots)
		}
		out2, err2 := Clean(out, roots)
		if err2 != nil || out2 != out {
			t.Fatalf("Clean(%q) = %q not idempotent: (%q, %v)", raw, out, out2, err2)
		}
	})
}
