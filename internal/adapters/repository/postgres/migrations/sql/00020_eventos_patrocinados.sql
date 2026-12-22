-- Posiciones patrocinadas en Destacados (dic 2026): un evento con sponsored_position ocupa siempre ese lugar del
-- carrusel de GET /v1/events/featured (1 = primero), para todos, sin importar intereses ni "No me interesa".
-- Ver domain/event_sponsored.go. Se carga a mano (UPDATE events SET sponsored_position = 1 WHERE id = ...) y deja
-- de salir solo cuando el evento termina; para sacarlo antes, volver la columna a NULL.
-- Solo agrega una columna nullable: no reescribe la tabla ni toca filas.

-- +goose Up
ALTER TABLE events ADD COLUMN IF NOT EXISTS sponsored_position SMALLINT;
ALTER TABLE events DROP CONSTRAINT IF EXISTS events_sponsored_position_check;
-- NOT VALID: no recorre las filas existentes (todas tienen NULL); igual se aplica a cada INSERT/UPDATE.
ALTER TABLE events ADD CONSTRAINT events_sponsored_position_check
    CHECK (sponsored_position IS NULL OR sponsored_position BETWEEN 1 AND 20) NOT VALID;

-- +goose Down
ALTER TABLE events DROP CONSTRAINT IF EXISTS events_sponsored_position_check;
ALTER TABLE events DROP COLUMN IF EXISTS sponsored_position;
