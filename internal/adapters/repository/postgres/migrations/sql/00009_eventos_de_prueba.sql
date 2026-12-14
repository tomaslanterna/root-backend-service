-- Eventos de prueba ocultos: los crean los testers (para probar geocerca, live-status, pasos y puesta al día en
-- cualquier lugar) y no los ve nadie más. Toda consulta que liste eventos tiene que excluir test_only.
-- Los testers se cargan a mano: INSERT INTO event_testers(user_id) VALUES ('<uuid>');

-- +goose Up
ALTER TABLE events ADD COLUMN IF NOT EXISTS test_only BOOLEAN NOT NULL DEFAULT false;

CREATE TABLE IF NOT EXISTS event_testers (
    user_id UUID PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- GET /v1/test-events: los eventos de prueba son pocos; el índice parcial los encuentra sin recorrer la tabla.
CREATE INDEX IF NOT EXISTS events_test_only_date_idx ON events (date DESC) WHERE test_only;

-- +goose Down
DROP INDEX IF EXISTS events_test_only_date_idx;
DROP TABLE IF EXISTS event_testers;
ALTER TABLE events DROP COLUMN IF EXISTS test_only;
