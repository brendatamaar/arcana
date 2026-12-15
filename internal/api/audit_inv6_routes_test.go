package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/brendatamaar/arcana/internal/audit"
	"github.com/brendatamaar/arcana/internal/auth"
	"github.com/brendatamaar/arcana/internal/config"
	"github.com/brendatamaar/arcana/internal/events"
	"github.com/brendatamaar/arcana/internal/helper/protocol"
	"github.com/brendatamaar/arcana/internal/orchestrator"
	"github.com/brendatamaar/arcana/internal/runtime/fake"
	"github.com/brendatamaar/arcana/internal/store"
	"github.com/brendatamaar/arcana/internal/store/db"
)

// TestAudit_INV6_CompleteRouteMatrix verifies INV-6 ("Keys stay apart") across EVERY route
// declared in api/openapi.yaml using two non-admin keys (keyA, keyB) and an admin key.
// It fails automatically if any route in api/openapi.yaml lacks a test case.
func TestAudit_INV6_CompleteRouteMatrix(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	database, err := store.Open(ctx, filepath.Join(dir, "inv6.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })

	aud, err := audit.New(audit.SQLBackend{Store: database}, audit.SystemClock{}, 30, 32, nil)
	if err != nil {
		t.Fatal(err)
	}
	keys := auth.New(database, auth.SystemClock{}, aud)
	keys.WithSessions(auth.SessionPolicy{TTL: time.Hour})
	_, adminSecret, err := keys.Create(ctx, "admin", true)
	if err != nil {
		t.Fatal(err)
	}
	keyAInfo, secretA, err := keys.Create(ctx, "tenant-a", false)
	if err != nil {
		t.Fatal(err)
	}
	_, secretB, err := keys.Create(ctx, "tenant-b", false)
	if err != nil {
		t.Fatal(err)
	}

	driver := fake.New()
	cfg := config.Default()
	cfg.DataDir = dir
	bus := events.NewBus(orchestrator.SystemClock{}, 100, 16)
	svc := orchestrator.New(database, driver, cfg, orchestrator.SystemClock{}, aud).WithEvents(bus)
	handler := New(keys, slog.New(slog.NewTextHandler(io.Discard, nil)), cfg.Limits.Files, svc, Options{Audit: aud, HeartbeatInterval: 50 * time.Millisecond})

	// Seed resources owned by keyA: sandbox sbxA, exec execA, snapshot snapA, and events.
	pA := auth.Principal{ID: keyAInfo.ID}
	sbxA, err := svc.Create(ctx, pA, orchestrator.CreateRequest{Template: "base"})
	if err != nil {
		t.Fatal(err)
	}
	// Queue a valid exec + status script for sbxA so execA exists in DB and output tails.
	statusJSON := func(id string) []byte {
		b, _ := json.Marshal(protocol.Status{ID: id, ExitCode: 0, CleanupComplete: true})
		return b
	}
	// Run a real exec on sbxA through API or directly via fake script? Easier: insert a completed exec
	// via s.CreateExec or run a quick exec with fake.Driver!
	// Even simpler: use driver.QueueExec for the command and status — wait, execID is random, so
	// insert one exec row directly in SQLite for sbxA + publish events for sbxA and pool.
	if _, err := database.Queries.CreateExec(ctx, storeExecParams(sbxA.ID, "exe_tenantaaaaaaaaaaaaaa")); err != nil {
		t.Fatal(err)
	}
	_ = statusJSON
	execA := "exe_tenantaaaaaaaaaaaaaa"
	if _, err := database.Queries.CreateSnapshot(ctx, storeSnapParams("snp_tenantaaaaaaaaaaaaaa", keyAInfo.ID, sbxA.ID)); err != nil {
		t.Fatal(err)
	}
	snapA := "snp_tenantaaaaaaaaaaaaaa"
	bus.Publish(events.SandboxCreated, keyAInfo.ID, sbxA.ID, map[string]any{"template": "base"})
	bus.Publish(events.PoolChanged, "", "", map[string]any{"template": "base", "available": 1})

	covered := make(map[string]bool)
	mark := func(method, pattern string) {
		covered[method+" "+pattern] = true
	}

	// Helper to send a Bearer request with custom content type.
	doReq := func(method, urlPath, token, contentType, body string, extraHeaders map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, urlPath, strings.NewReader(body))
		if contentType != "" {
			r.Header.Set("Content-Type", contentType)
		}
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		for k, v := range extraHeaders {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}

	// 1. Sandbox-ID path routes: keyB MUST get 404 (not 200, not 403) for keyA's sandbox.
	sandboxPathCases := []struct {
		method, pattern, urlPath, ctype, body string
	}{
		{"GET", "/v1/sandboxes/{id}", "/v1/sandboxes/" + sbxA.ID, "", ""},
		{"DELETE", "/v1/sandboxes/{id}", "/v1/sandboxes/" + sbxA.ID, "", ""},
		{"POST", "/v1/sandboxes/{id}/keepalive", "/v1/sandboxes/" + sbxA.ID + "/keepalive", "", ""},
		{"POST", "/v1/sandboxes/{id}/exec", "/v1/sandboxes/" + sbxA.ID + "/exec", "application/json", `{"cmd":["echo","hi"]}`},
		{"GET", "/v1/sandboxes/{id}/exec/stream", "/v1/sandboxes/" + sbxA.ID + "/exec/stream", "", ""},
		{"GET", "/v1/sandboxes/{id}/files", "/v1/sandboxes/" + sbxA.ID + "/files?path=/workspace/a", "", ""},
		{"PUT", "/v1/sandboxes/{id}/files", "/v1/sandboxes/" + sbxA.ID + "/files?path=/workspace/a", "application/octet-stream", "hi"},
		{"DELETE", "/v1/sandboxes/{id}/files", "/v1/sandboxes/" + sbxA.ID + "/files?path=/workspace/a", "", ""},
		{"GET", "/v1/sandboxes/{id}/files/list", "/v1/sandboxes/" + sbxA.ID + "/files/list?path=/workspace", "", ""},
		{"GET", "/v1/sandboxes/{id}/files/archive", "/v1/sandboxes/" + sbxA.ID + "/files/archive?path=/workspace", "", ""},
		{"PUT", "/v1/sandboxes/{id}/files/archive", "/v1/sandboxes/" + sbxA.ID + "/files/archive?path=/workspace", "application/gzip", "x"},
		{"POST", "/v1/sandboxes/{id}/snapshots", "/v1/sandboxes/" + sbxA.ID + "/snapshots", "", ""},
		{"GET", "/v1/sandboxes/{id}/history", "/v1/sandboxes/" + sbxA.ID + "/history", "", ""},
		{"GET", "/v1/sandboxes/{id}/execs", "/v1/sandboxes/" + sbxA.ID + "/execs?cursor=" + execA, "", ""},
		{"GET", "/v1/sandboxes/{id}/execs/{exec_id}/output", "/v1/sandboxes/" + sbxA.ID + "/execs/" + execA + "/output", "", ""},
	}
	for _, tc := range sandboxPathCases {
		mark(tc.method, tc.pattern)
		w := doReq(tc.method, tc.urlPath, secretB, tc.ctype, tc.body, nil)
		if w.Code != http.StatusNotFound {
			t.Errorf("INV-6 VIOLATION on %s %s (keyB accessing keyA's sandbox): status=%d want 404 body=%s", tc.method, tc.pattern, w.Code, w.Body.String())
		}
	}

	// 2. Snapshot-ID path routes: keyB MUST get 404 for keyA's snapshot.
	snapPathCases := []struct {
		method, pattern, urlPath, ctype, body string
	}{
		{"GET", "/v1/snapshots/{id}", "/v1/snapshots/" + snapA, "", ""},
		{"DELETE", "/v1/snapshots/{id}", "/v1/snapshots/" + snapA, "", ""},
		{"POST", "/v1/snapshots/{id}/fork", "/v1/snapshots/" + snapA + "/fork", "application/json", `{"count":1}`},
	}
	for _, tc := range snapPathCases {
		mark(tc.method, tc.pattern)
		w := doReq(tc.method, tc.urlPath, secretB, tc.ctype, tc.body, nil)
		if w.Code != http.StatusNotFound {
			t.Errorf("INV-6 VIOLATION on %s %s (keyB accessing keyA's snapshot): status=%d want 404 body=%s", tc.method, tc.pattern, w.Code, w.Body.String())
		}
	}

	// 3. Body ID route: POST /v1/sandboxes with from_snapshot=snapA MUST return 404 to keyB!
	mark("POST", "/v1/sandboxes")
	w := doReq("POST", "/v1/sandboxes", secretB, "application/json", `{"template":"base","from_snapshot":"`+snapA+`"}`, nil)
	if w.Code != http.StatusNotFound {
		t.Errorf("INV-6 VIOLATION on POST /v1/sandboxes (from_snapshot=keyA's snapshot): status=%d want 404 body=%s", w.Code, w.Body.String())
	}

	// 4. List + cursor routes: keyB MUST see 0 of keyA's items even when passing keyA's ID as cursor.
	mark("GET", "/v1/sandboxes")
	w = doReq("GET", "/v1/sandboxes?cursor=sbx_0", secretB, "", "", nil)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), sbxA.ID) {
		t.Errorf("INV-6 VIOLATION on GET /v1/sandboxes: status=%d leaked=%v", w.Code, strings.Contains(w.Body.String(), sbxA.ID))
	}
	mark("GET", "/v1/snapshots")
	w = doReq("GET", "/v1/snapshots?cursor=snp_0", secretB, "", "", nil)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), snapA) {
		t.Errorf("INV-6 VIOLATION on GET /v1/snapshots: status=%d leaked=%v", w.Code, strings.Contains(w.Body.String(), snapA))
	}

	// 5. SSE /v1/events with Last-Event-ID=0: keyB must NOT receive keyA's sandbox event or pool.changed.
	mark("GET", "/v1/events")
	evCtx, evCancel := context.WithTimeout(ctx, 120*time.Millisecond)
	defer evCancel()
	evReq := httptest.NewRequest("GET", "/v1/events", nil).WithContext(evCtx)
	evReq.Header.Set("Authorization", "Bearer "+secretB)
	evReq.Header.Set("Last-Event-ID", "0")
	evRec := httptest.NewRecorder()
	handler.ServeHTTP(evRec, evReq)
	if evRec.Code != http.StatusOK {
		t.Errorf("GET /v1/events status=%d want 200", evRec.Code)
	}
	if strings.Contains(evRec.Body.String(), sbxA.ID) || strings.Contains(evRec.Body.String(), "pool.changed") {
		t.Errorf("INV-6 VIOLATION on GET /v1/events (Last-Event-ID=0): leaked keyA or pool event: %s", evRec.Body.String())
	}

	// 6. GET /v1/overview: keyB must NOT see keyA's active sandboxes or pool fill.
	mark("GET", "/v1/overview")
	w = doReq("GET", "/v1/overview", secretB, "", "", nil)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), sbxA.ID) || strings.Contains(w.Body.String(), `"count":1`) {
		t.Errorf("INV-6 VIOLATION on GET /v1/overview: status=%d body=%s", w.Code, w.Body.String())
	}

	// 7. Admin-only routes: keyB MUST get 403.
	adminCases := []struct {
		method, pattern, urlPath, ctype, body string
	}{
		{"GET", "/v1/audit", "/v1/audit", "", ""},
		{"GET", "/v1/keys", "/v1/keys", "", ""},
		{"POST", "/v1/keys", "/v1/keys", "application/json", `{"name":"x"}`},
		{"DELETE", "/v1/keys/{id}", "/v1/keys/" + keyAInfo.ID, "", ""},
	}
	for _, tc := range adminCases {
		mark(tc.method, tc.pattern)
		w := doReq(tc.method, tc.urlPath, secretB, tc.ctype, tc.body, nil)
		if w.Code != http.StatusForbidden {
			t.Errorf("INV-6 VIOLATION on admin route %s %s for non-admin keyB: status=%d want 403", tc.method, tc.pattern, w.Code)
		}
	}

	// 8. Sessions: keyB cannot read or delete keyA's session; each key only sees its own session.
	mark("POST", "/v1/sessions")
	mark("GET", "/v1/sessions/current")
	mark("DELETE", "/v1/sessions/current")
	wSessA := doReq("POST", "/v1/sessions", secretA, "", "", nil)
	if wSessA.Code != http.StatusCreated {
		t.Fatalf("POST /v1/sessions for keyA failed: %d", wSessA.Code)
	}
	wSessB := doReq("POST", "/v1/sessions", secretB, "", "", nil)
	if wSessB.Code != http.StatusCreated {
		t.Fatalf("POST /v1/sessions for keyB failed: %d", wSessB.Code)
	}
	cookieB := wSessB.Result().Cookies()[0]
	var sessBData struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(wSessB.Body.Bytes(), &sessBData)
	rCur := httptest.NewRequest("GET", "/v1/sessions/current", nil)
	rCur.Host = "127.0.0.1:7070"
	rCur.Header.Set("Origin", "http://127.0.0.1:7070")
	rCur.AddCookie(cookieB)
	wCur := httptest.NewRecorder()
	handler.ServeHTTP(wCur, rCur)
	if wCur.Code != http.StatusOK || !strings.Contains(wCur.Body.String(), sessBData.ID) {
		t.Errorf("GET /v1/sessions/current unexpected: %d %s", wCur.Code, wCur.Body.String())
	}
	rDel := httptest.NewRequest("DELETE", "/v1/sessions/current", nil)
	rDel.Host = "127.0.0.1:7070"
	rDel.Header.Set("Origin", "http://127.0.0.1:7070")
	rDel.AddCookie(cookieB)
	wDel := httptest.NewRecorder()
	handler.ServeHTTP(wDel, rDel)
	if wDel.Code != http.StatusNoContent {
		t.Errorf("DELETE /v1/sessions/current unexpected: %d", wDel.Code)
	}
	// Verify keyA's session is STILL valid after keyB logged out!
	cookieA := wSessA.Result().Cookies()[0]
	rCurA := httptest.NewRequest("GET", "/v1/sessions/current", nil)
	rCurA.Host = "127.0.0.1:7070"
	rCurA.Header.Set("Origin", "http://127.0.0.1:7070")
	rCurA.AddCookie(cookieA)
	wCurA := httptest.NewRecorder()
	handler.ServeHTTP(wCurA, rCurA)
	if wCurA.Code != http.StatusOK {
		t.Errorf("INV-6 VIOLATION: keyB logout affected keyA session: status=%d", wCurA.Code)
	}

	// 9. Public/shared read routes + sanity check admin CAN see sbxA.
	mark("GET", "/v1/health")
	if w := doReq("GET", "/v1/health", "", "", "", nil); w.Code != http.StatusOK {
		t.Errorf("GET /v1/health status=%d", w.Code)
	}
	mark("GET", "/v1/templates")
	if w := doReq("GET", "/v1/templates", secretB, "", "", nil); w.Code != http.StatusOK {
		t.Errorf("GET /v1/templates status=%d", w.Code)
	}
	if w := doReq("GET", "/v1/sandboxes/"+sbxA.ID, adminSecret, "", "", nil); w.Code != http.StatusOK {
		t.Errorf("admin could not see sbxA: %d", w.Code)
	}

	// 10. Completeness check: EVERY (method, path) in api/openapi.yaml MUST be in `covered`.
	loader := openapi3.NewLoader()
	doc, err := loader.LoadFromFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for path, item := range doc.Paths.Map() {
		for method := range item.Operations() {
			key := method + " " + path
			if !covered[key] {
				t.Errorf("INV-6 ROUTE MATRIX INCOMPLETE: OpenAPI route %q has no test case!", key)
			}
		}
	}
}

func storeExecParams(sandboxID, execID string) db.CreateExecParams {
	return db.CreateExecParams{
		ID:        execID,
		SandboxID: sandboxID,
		Command:   `["echo","hi"]`,
		Cwd:       sql.NullString{String: "/workspace", Valid: true},
		StartedAt: time.Now().UTC(),
	}
}

func storeSnapParams(snapID, ownerKeyID, sandboxID string) db.CreateSnapshotParams {
	return db.CreateSnapshotParams{
		ID:              snapID,
		OwnerKeyID:      ownerKeyID,
		SourceSandboxID: sandboxID,
		Template:        "base",
		Spec:            "{}",
		Path:            "/tmp/snap.tar",
		SizeBytes:       128,
		Sha256:          "0000000000000000000000000000000000000000000000000000000000000000",
		CreatedAt:       time.Now().UTC(),
	}
}
