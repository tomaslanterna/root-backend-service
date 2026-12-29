-- Aviso al equipo por cada evento enviado desde "Publicar evento" (dic 2026). NULL = todavía no se mandó el mail a
-- SUPPORT_EMAIL. Los que ya estaban en revisión quedan en NULL a propósito: nadie se había enterado de esos envíos.

-- +goose Up
ALTER TABLE event_submissions ADD COLUMN IF NOT EXISTS team_notified_at TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS event_submissions_team_pending_idx ON event_submissions (created_at)
    WHERE status = 'pending' AND team_notified_at IS NULL;

-- +goose Down
DROP INDEX IF EXISTS event_submissions_team_pending_idx;
ALTER TABLE event_submissions DROP COLUMN IF EXISTS team_notified_at;
