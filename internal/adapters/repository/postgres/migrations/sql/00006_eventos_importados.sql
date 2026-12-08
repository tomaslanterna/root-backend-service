-- Columnas del importador de eventos (cmd/import_events). Hasta ahora las creaba el propio importador en cada
-- corrida (EnsureSchema, con ALTER TABLE sobre producción); pasan a ser una migración más. En una base donde el
-- importador ya corrió no cambia nada.
-- source_url: la página propia del evento de donde salió (ticketera o agendaelectronica.uy); evita importarlo dos veces.
-- city: ciudad del evento según la fuente o la geocodificación.

-- +goose Up
ALTER TABLE events ADD COLUMN IF NOT EXISTS source_url TEXT;
ALTER TABLE events ADD COLUMN IF NOT EXISTS city TEXT;
CREATE UNIQUE INDEX IF NOT EXISTS events_source_url_uidx ON events (source_url) WHERE source_url IS NOT NULL;

-- +goose Down
-- Las columnas quedan: tienen datos de eventos ya importados.
DROP INDEX IF EXISTS events_source_url_uidx;
