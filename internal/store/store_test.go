package store

import (
	"context"
	"database/sql"
	"io/fs"
	"path/filepath"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/brendatamaar/arcana/internal/store/db"
)

func TestOpen_MigratesAndReopens(t *testing.T) {
	ctx := context.Background()
	filename := filepath.Join(t.TempDir(), "state", "arcana.db")
	s, err := Open(ctx, filename)
	if err != nil {
		t.Fatal(err)
	}
	original := s.InstallID
	if original == "" {
		t.Fatal("missing install ID")
	}
	for _, table := range []string{"api_keys", "sandboxes", "execs", "meta"} {
		var found string
		if err := s.SQL.QueryRowContext(ctx, "SELECT name FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&found); err != nil {
			t.Fatalf("table %s: %v", table, err)
		}
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, filename)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	if s.InstallID != original {
		t.Fatalf("installation ID changed: %q -> %q", original, s.InstallID)
	}
	var migrations int
	if err = s.SQL.QueryRowContext(ctx, "SELECT count(*) FROM goose_db_version WHERE version_id=1 AND is_applied=1").Scan(&migrations); err != nil || migrations != 1 {
		t.Fatalf("migration reapplied: %d %v", migrations, err)
	}
}

func TestOpen_ConnectionSettingsAndQueries(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "special # name.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	for pragma, want := range map[string]string{"journal_mode": "wal", "foreign_keys": "1", "busy_timeout": "5000"} {
		var got string
		if err := s.SQL.QueryRowContext(ctx, "PRAGMA "+pragma).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("%s = %q, want %q", pragma, got, want)
		}
	}
	if s.SQL.Stats().MaxOpenConnections != 1 {
		t.Fatal("writer pool is not limited")
	}
	now := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	params := db.CreateKeyParams{ID: "key_a", Name: "test", Prefix: "arc_live", Hash: []byte("hash"), IsAdmin: 1, CreatedAt: now}
	key, err := s.Queries.CreateKey(ctx, params)
	if err != nil {
		t.Fatal(err)
	}
	if key.Name != "test" || !key.CreatedAt.Equal(now) {
		t.Fatalf("key round trip: %+v", key)
	}
	if _, err = s.Queries.CreateKey(ctx, params); err == nil {
		t.Fatal("duplicate key accepted")
	}
	got, err := s.Queries.GetKeyByHash(ctx, []byte("hash"))
	if err != nil || got.ID != key.ID {
		t.Fatalf("lookup: %+v %v", got, err)
	}
	if _, err = s.SQL.ExecContext(ctx, "INSERT INTO execs (id,sandbox_id,command,is_shell,started_at) VALUES ('exe_a','missing','[]',0,?)", now); err == nil {
		t.Fatal("foreign key not enforced")
	}
	count, err := s.Queries.CountKeys(ctx)
	if err != nil || count != 1 {
		t.Fatalf("count: %d %v", count, err)
	}
	changed, err := s.Queries.RevokeKey(ctx, db.RevokeKeyParams{ID: key.ID, RevokedAt: sql.NullTime{Time: now, Valid: true}})
	if err != nil || changed != 1 {
		t.Fatalf("revoke: %d %v", changed, err)
	}
	changed, err = s.Queries.RevokeKey(ctx, db.RevokeKeyParams{ID: key.ID, RevokedAt: sql.NullTime{Time: now, Valid: true}})
	if err != nil || changed != 0 {
		t.Fatalf("second revoke: %d %v", changed, err)
	}
}

func TestOpen_RejectsInvalidPathsAndCancellation(t *testing.T) {
	if _, err := Open(context.Background(), ""); err == nil {
		t.Fatal("accepted empty path")
	}
	if _, err := Open(context.Background(), t.TempDir()); err == nil {
		t.Fatal("accepted directory")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Open(ctx, filepath.Join(t.TempDir(), "cancelled.db")); err == nil {
		t.Fatal("ignored cancellation")
	}
}

func TestQueries_ListLimitsAreBounded(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "limits.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	_, err = s.SQL.ExecContext(ctx, `WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<1001)
 INSERT INTO api_keys(id,name,prefix,hash,is_admin,created_at)
 SELECT printf('key_%04d',x),'test','prefix',CAST(printf('hash_%04d',x) AS BLOB),0,'2026-11-01 00:00:00' FROM n`)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ limit, want int64 }{{-1, 1}, {2, 2}, {5000, 1000}} {
		rows, err := s.Queries.ListKeys(ctx, db.ListKeysParams{ID: "", PageLimit: tt.limit})
		if err != nil {
			t.Fatal(err)
		}
		if int64(len(rows)) != tt.want {
			t.Fatalf("limit %d returned %d rows, want %d", tt.limit, len(rows), tt.want)
		}
	}
}

func TestOpen_AddsExecKindToExistingData(t *testing.T) {
	ctx := context.Background()
	filename := filepath.Join(t.TempDir(), "old.db")
	old, err := sql.Open("sqlite", filename)
	if err != nil {
		t.Fatal(err)
	}
	source, err := fs.Sub(migrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, old, source, goose.WithDisableGlobalRegistry(true), goose.WithLogger(goose.NopLogger()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = provider.UpTo(ctx, 6); err != nil {
		t.Fatal(err)
	}
	if _, err = old.ExecContext(ctx, `INSERT INTO api_keys(id,name,prefix,hash,created_at) VALUES ('key_a','a','p','h','2026-11-01 00:00:00 +0000 UTC');
INSERT INTO sandboxes(id,owner_key_id,template,runtime,state,source,network_mode,created_at,expires_at,idle_timeout_seconds,last_activity_at)
 VALUES ('sbx_a','key_a','base','runsc','running','cold','none','2026-11-01 00:00:00 +0000 UTC','2026-11-02 00:00:00 +0000 UTC',30,'2026-11-01 00:00:00 +0000 UTC');
INSERT INTO execs(id,sandbox_id,command,is_shell,started_at,internal,exit_code) VALUES
 ('exe_user','sbx_a','["ls"]',0,'2026-11-01 00:00:00 +0000 UTC',0,7),
 ('exe_userdu','sbx_a','["du","-sb","/workspace"]',0,'2026-11-01 00:00:00 +0000 UTC',0,0),
 ('exe_file','sbx_a','["/bin/tar","-czf","-","-C","/workspace","."]',0,'2026-11-01 00:00:00 +0000 UTC',1,0),
 ('exe_watchdog','sbx_a','["du","-sb","/workspace"]',0,'2026-11-01 00:00:00 +0000 UTC',1,0)`); err != nil {
		t.Fatal(err)
	}
	if err = old.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, filename)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	for id, want := range map[string]string{"exe_user": "user", "exe_userdu": "user", "exe_file": "file", "exe_watchdog": "watchdog"} {
		row, err := s.Queries.GetExec(ctx, id)
		if err != nil || row.Kind != want || row.SandboxID != "sbx_a" {
			t.Fatalf("%s: kind %q, want %q (%v)", id, row.Kind, want, err)
		}
	}
	if row, err := s.Queries.GetExec(ctx, "exe_user"); err != nil || row.ExitCode.Int64 != 7 || row.Internal != 0 {
		t.Fatalf("existing data changed: %+v %v", row, err)
	}
	if _, err = s.SQL.ExecContext(ctx, "UPDATE execs SET kind = 'other' WHERE id = 'exe_user'"); err == nil {
		t.Fatal("unknown exec kind accepted")
	}
}
