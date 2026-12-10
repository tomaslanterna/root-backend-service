-- País de la fiesta en "Mandanos tu evento" (event_submissions). Hasta ahora, al publicarlo, el evento tomaba el país
-- del perfil de quien lo mandó. NULL = envíos anteriores o de apps que todavía no lo mandan: siguen con esa regla.

-- +goose Up
ALTER TABLE event_submissions ADD COLUMN IF NOT EXISTS country TEXT CHECK (country IN ('UY', 'AR'));

-- +goose Down
ALTER TABLE event_submissions DROP COLUMN IF EXISTS country;
