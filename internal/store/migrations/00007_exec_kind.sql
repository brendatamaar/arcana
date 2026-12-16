-- +goose Up
-- Idle expiry must know whose work an unfinished exec is (INV-3): user commands and file transfers keep a
-- sandbox alive, the workspace watchdog does not. `internal` cannot tell the last two apart.
ALTER TABLE execs ADD COLUMN kind TEXT NOT NULL DEFAULT 'user' CHECK (kind IN ('user','file','watchdog'));
UPDATE execs SET kind = CASE WHEN command = '["du","-sb","/workspace"]' THEN 'watchdog' ELSE 'file' END WHERE internal = 1;
-- The reaper asks for unfinished work every second, so it must not scan a long exec history.
CREATE INDEX execs_unfinished ON execs(sandbox_id) WHERE ended_at IS NULL;

-- +goose Down
DROP INDEX execs_unfinished;
ALTER TABLE execs DROP COLUMN kind;
