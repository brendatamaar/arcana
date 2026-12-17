-- name: GetMeta :one
SELECT value FROM meta WHERE key = ?;

-- name: SetMetaIfAbsent :exec
INSERT INTO meta (key,value) VALUES (?,?) ON CONFLICT(key) DO NOTHING;

-- name: CreateKey :one
INSERT INTO api_keys (id,name,prefix,hash,is_admin,created_at) VALUES (?,?,?,?,?,?) RETURNING *;

-- name: GetKey :one
SELECT * FROM api_keys WHERE id = ?;

-- name: GetKeyByHash :one
SELECT * FROM api_keys WHERE hash = ?;

-- name: ListKeys :many
SELECT * FROM api_keys WHERE id > ? ORDER BY id LIMIT MIN(MAX(CAST(sqlc.arg(page_limit) AS INTEGER), 1), 1000);

-- name: RevokeKey :execrows
UPDATE api_keys SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL;

-- name: TouchKey :exec
UPDATE api_keys SET last_used_at = ? WHERE id = ? AND revoked_at IS NULL;

-- name: CountKeys :one
SELECT count(*) FROM api_keys;

-- name: CreateSandbox :one
INSERT INTO sandboxes (id,owner_key_id,template,runtime,state,container_id,source,cpus,memory_mb,disk_mb,pids,network_mode,network_allow,env_keys,labels,from_snapshot_id,created_at,expires_at,idle_timeout_seconds,last_activity_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) RETURNING *;

-- name: GetSandbox :one
SELECT * FROM sandboxes WHERE id = ?;

-- name: ListSandboxes :many
SELECT * FROM sandboxes WHERE id > ? AND (sqlc.arg(owner) = '' OR owner_key_id = sqlc.arg(owner)) AND (sqlc.arg(state) = '' OR state = sqlc.arg(state))
AND (sqlc.arg(label_key) = '' OR labels ->> sqlc.arg(label_key) = sqlc.arg(label_value))
ORDER BY id LIMIT MIN(MAX(CAST(sqlc.arg(page_limit) AS INTEGER), 1), 1000);

-- name: RecordSandboxTransition :exec
INSERT INTO sandbox_transitions(sandbox_id,state,at,reason) VALUES (?,?,?,?);

-- name: CountActiveSandboxes :one
SELECT count(*) FROM sandboxes WHERE state IN ('creating','running','destroying') AND (sqlc.arg(owner) = '' OR owner_key_id = sqlc.arg(owner));

-- name: UpdateSandboxState :execrows
UPDATE sandboxes SET state = ?, container_id = ?, ended_at = ?, end_reason = ? WHERE id = ? AND state = sqlc.arg(previous_state);

-- name: ExpireIdleSandbox :execrows
-- One statement decides and records idle expiry, so activity or work that starts first always wins.
-- Any unfinished exec other than a watchdog scan is work in progress, and so is a restore that is
-- still checking its archive: a snapshot sandbox whose first file transfer has not been recorded yet.
UPDATE sandboxes SET state = 'destroying', end_reason = 'idle'
WHERE sandboxes.id = sqlc.arg(id) AND sandboxes.state = 'running' AND sandboxes.idle_timeout_seconds > 0 AND sandboxes.last_activity_at <= sqlc.arg(idle_since)
AND NOT EXISTS (SELECT 1 FROM execs WHERE execs.sandbox_id = sandboxes.id AND execs.ended_at IS NULL AND execs.kind <> 'watchdog')
AND (sandboxes.source <> 'snapshot' OR EXISTS (SELECT 1 FROM execs WHERE execs.sandbox_id = sandboxes.id AND execs.kind = 'file'));

-- name: TouchSandbox :execrows
UPDATE sandboxes SET last_activity_at = MAX(last_activity_at,sqlc.arg(last_activity_at)) WHERE id = sqlc.arg(id) AND state = 'running';

-- name: CreateExec :one
INSERT INTO execs (id,sandbox_id,command,is_shell,cwd,tty,started_at,internal,kind)
SELECT sqlc.arg(id), sandboxes.id, sqlc.arg(command), sqlc.arg(is_shell), sqlc.arg(cwd), sqlc.arg(tty), sqlc.arg(started_at), sqlc.arg(internal), sqlc.arg(kind)
FROM sandboxes
WHERE sandboxes.id = sqlc.arg(sandbox_id) AND sandboxes.state = 'running'
RETURNING *;

-- name: GetExec :one
SELECT * FROM execs WHERE id = ?;

-- name: FinishExec :execrows
UPDATE execs SET ended_at = ?,exit_code = ?,timed_out = ?,cancelled = ?,truncated = ?,stdout_bytes = ?,stderr_bytes = ? WHERE id = ? AND ended_at IS NULL;

-- name: ListExecs :many
SELECT * FROM execs WHERE sandbox_id = ? AND id > ? ORDER BY id LIMIT MIN(MAX(CAST(sqlc.arg(page_limit) AS INTEGER), 1), 1000);

-- name: ListActiveSandboxes :many
SELECT * FROM sandboxes WHERE id > ? AND state IN ('creating','running','destroying') ORDER BY id LIMIT 1000;

-- name: HasInterruptedWork :one
-- For startup only. An unfinished disk check is no one's work, see INV-5. Besides unfinished work, a snapshot
-- sandbox whose restore is not recorded as a success was cut off before, during or after it, so its files
-- are incomplete. Rows older than migration 00006 record that transfer as kind 'user'.
SELECT EXISTS(SELECT 1 FROM execs WHERE execs.sandbox_id = sqlc.arg(id) AND execs.ended_at IS NULL AND execs.kind <> 'watchdog'
UNION ALL SELECT 1 FROM sandboxes WHERE sandboxes.id = sqlc.arg(id) AND sandboxes.source = 'snapshot'
 AND NOT EXISTS (SELECT 1 FROM execs WHERE execs.sandbox_id = sandboxes.id AND execs.kind <> 'watchdog' AND execs.exit_code = 0));

-- name: FailUnfinishedExecs :exec
UPDATE execs SET ended_at = ?, cancelled = 1 WHERE sandbox_id = ? AND ended_at IS NULL;

-- name: CreateSnapshot :one
INSERT INTO snapshots (id,owner_key_id,source_sandbox_id,template,spec,path,size_bytes,sha256,created_at) VALUES (?,?,?,?,?,?,?,?,?) RETURNING *;

-- name: GetSnapshot :one
SELECT * FROM snapshots WHERE id = ?;

-- name: ListSnapshots :many
SELECT * FROM snapshots WHERE id > ? AND (sqlc.arg(owner) = '' OR owner_key_id = sqlc.arg(owner))
ORDER BY id LIMIT MIN(MAX(CAST(sqlc.arg(page_limit) AS INTEGER), 1), 1000);

-- name: DeleteSnapshot :execrows
DELETE FROM snapshots WHERE id = ?;

-- name: CountSnapshots :one
SELECT count(*) FROM snapshots WHERE sqlc.arg(owner) = '' OR owner_key_id = sqlc.arg(owner);

-- name: SumSnapshotBytes :one
SELECT CAST(COALESCE(SUM(size_bytes),0) AS INTEGER) FROM snapshots;

-- name: CreateSession :one
INSERT INTO sessions (id,key_id,token_hash,created_at,expires_at,last_seen_at) VALUES (?,?,?,?,?,?) RETURNING *;

-- name: GetSessionByHash :one
SELECT s.id, s.key_id, s.expires_at, s.last_seen_at, k.is_admin, k.revoked_at AS key_revoked_at
FROM sessions s JOIN api_keys k ON k.id = s.key_id WHERE s.token_hash = ?;

-- name: TouchSession :exec
UPDATE sessions SET last_seen_at = ? WHERE id = ?;

-- name: DeleteSession :execrows
DELETE FROM sessions WHERE id = ?;

-- name: DeleteExpiredSessions :execrows
DELETE FROM sessions WHERE expires_at <= ?;

-- name: CountSessionsForKey :one
SELECT count(*) FROM sessions WHERE key_id = ?;

-- name: DeleteOldestSessionsForKey :execrows
DELETE FROM sessions WHERE id IN (SELECT o.id FROM sessions o WHERE o.key_id = ? ORDER BY o.created_at, o.id LIMIT ?);

-- name: CountActiveSessions :one
SELECT count(*) FROM sessions s JOIN api_keys k ON k.id = s.key_id WHERE s.expires_at > ? AND k.revoked_at IS NULL;

-- name: ListExecsNewestFirst :many
SELECT x.* FROM execs x WHERE x.sandbox_id = sqlc.arg(sandbox_id) AND x.internal = 0
AND (sqlc.arg(cursor) = '' OR (x.started_at, x.id) < (SELECT e.started_at, e.id FROM execs e WHERE e.id = sqlc.arg(cursor)))
ORDER BY x.started_at DESC, x.id DESC LIMIT MIN(MAX(CAST(sqlc.arg(page_limit) AS INTEGER), 1), 1000);

-- name: CountActiveByTemplate :many
SELECT template, count(*) AS active FROM sandboxes WHERE state IN ('creating','running','destroying') AND (sqlc.arg(owner) = '' OR owner_key_id = sqlc.arg(owner))
GROUP BY template ORDER BY template;

-- name: RecentEndedSandboxes :many
SELECT * FROM sandboxes WHERE ended_at IS NOT NULL AND (sqlc.arg(owner) = '' OR owner_key_id = sqlc.arg(owner))
ORDER BY ended_at DESC, id DESC LIMIT MIN(MAX(CAST(sqlc.arg(page_limit) AS INTEGER), 1), 100);

-- name: ListSandboxTransitions :many
SELECT * FROM sandbox_transitions WHERE sandbox_id = ? ORDER BY sequence LIMIT 100;
