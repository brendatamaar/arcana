package orchestrator

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/brendatamaar/arcana/internal/helper/protocol"
)

func TestAudit_ParseStatus_Properties(t *testing.T) {
	const id = "exe_test0000000000000001"

	// Valid baseline cases for all exit codes 0..255.
	for code := 0; code <= 255; code++ {
		raw, err := json.Marshal(protocol.Status{
			ID:              id,
			ExitCode:        code,
			CleanupComplete: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		got, err := parseStatus(raw, id, protocol.TransportExit(code))
		if err != nil {
			t.Fatalf("valid status exit=%d rejected: %v", code, err)
		}
		if got.ExitCode != code || !got.CleanupComplete || got.ID != id {
			t.Fatalf("valid status exit=%d decoded unexpectedly: %+v", code, got)
		}
	}

	// Adversarial raw JSON inputs that MUST be rejected (INV-5).
	mustReject := []struct {
		name      string
		raw       []byte
		transport int
	}{
		{"empty", []byte(""), 0},
		{"truncated_json", []byte(`{"id":"` + id + `","exit_code":0`), 0},
		{"unknown_field", []byte(`{"id":"` + id + `","exit_code":0,"cleanup_complete":true,"extra":1}`), 0},
		{"trailing_garbage", []byte(`{"id":"` + id + `","exit_code":0,"cleanup_complete":true}{}`), 0},
		{"cleanup_incomplete", []byte(`{"id":"` + id + `","exit_code":0,"cleanup_complete":false}`), 0},
		{"id_mismatch", []byte(`{"id":"exe_other000000000000001","exit_code":0,"cleanup_complete":true}`), 0},
		{"exit_code_negative", []byte(`{"id":"` + id + `","exit_code":-1,"cleanup_complete":true}`), 0},
		{"exit_code_256", []byte(`{"id":"` + id + `","exit_code":256,"cleanup_complete":true}`), 0},
		{"transport_mismatch", []byte(`{"id":"` + id + `","exit_code":0,"cleanup_complete":true}`), protocol.TransportExit(1)},
		{"timed_out_and_cancelled", []byte(`{"id":"` + id + `","exit_code":137,"timed_out":true,"cancelled":true,"cleanup_complete":true}`), protocol.TransportExit(137)},
		{"signal_over_128", []byte(`{"id":"` + id + `","exit_code":137,"signal":"` + strings.Repeat("S", 129) + `","cleanup_complete":true}`), protocol.TransportExit(137)},
		{"over_4096_bytes", []byte(`{"id":"` + id + `","exit_code":0,"cleanup_complete":true}` + strings.Repeat(" ", 4096)), 0},
	}
	for _, tc := range mustReject {
		if got, err := parseStatus(tc.raw, id, tc.transport); err == nil {
			t.Errorf("parseStatus(%s) unexpectedly accepted: %+v", tc.name, got)
		}
	}
}

func FuzzAudit_ParseStatus(f *testing.F) {
	const id = "exe_fuzz0000000000000001"
	f.Add([]byte(`{"id":"`+id+`","exit_code":0,"cleanup_complete":true}`), 0)
	f.Add([]byte(`{"id":"`+id+`","exit_code":0,"cleanup_complete":false}`), 0)
	f.Add([]byte(`{"id":"`+id+`","exit_code":1,"cleanup_complete":true,"unknown":true}`), 1)
	f.Add([]byte(`not json`), 0)

	f.Fuzz(func(t *testing.T, data []byte, transport int) {
		got, err := parseStatus(data, id, transport)
		if err != nil {
			return
		}
		if len(data) > 4096 || got.ID != id || !got.CleanupComplete ||
			got.ExitCode < 0 || got.ExitCode > 255 ||
			protocol.TransportExit(got.ExitCode) != transport ||
			(got.TimedOut && got.Cancelled) || len(got.Signal) > 128 {
			t.Fatalf("parseStatus accepted invalid status %+v from %q (transport=%d)", got, string(data), transport)
		}
	})
}
