-- "No me interesa" (dic 2026): quien descarta un evento en la home (deslizar un destacado o el menú de mantener
-- apretado) deja de verlo en todos sus dispositivos, y los destacados bajan los eventos parecidos (mismo género).
-- Ver domain/event_dismissal.go.

-- +goose Up
CREATE TABLE IF NOT EXISTS event_dismissals (
    user_id    UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    event_id   UUID        NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    source     TEXT        NOT NULL DEFAULT 'menu' CHECK (source IN ('featured', 'menu')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, event_id)
);

CREATE INDEX IF NOT EXISTS event_dismissals_user_recent_idx ON event_dismissals (user_id, created_at DESC);

-- +goose Down
DROP TABLE IF EXISTS event_dismissals;
