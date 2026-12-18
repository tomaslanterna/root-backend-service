-- "Buscar a la crew" con el teléfono bloqueado (dic 2026). La app nativa de iOS, durante una fiesta con "voy" y con
-- "compartir en las fiestas" activado, sigue midiendo UWB en segundo plano (Nearby Interaction + Live Activity,
-- iOS 18.4+) y avisa que sigue ahí con POST /v1/finder/background. Ver domain/crew_finder_background.go.

-- +goose Up
-- Última vez que la app de user_id avisó desde segundo plano (o desde la app abierta fuera de la pantalla de búsqueda).
CREATE TABLE IF NOT EXISTS crew_finder_background (
    user_id UUID PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- A quién está localizando cada uno en la pantalla de búsqueda: al buscado le dice que lo están buscando.
CREATE TABLE IF NOT EXISTS crew_finder_searching (
    squad_id UUID NOT NULL REFERENCES squads(id) ON DELETE CASCADE,
    searcher_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    target_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (squad_id, searcher_id),
    CONSTRAINT crew_finder_searching_pair_check CHECK (searcher_id <> target_id)
);

CREATE INDEX IF NOT EXISTS crew_finder_searching_target_idx ON crew_finder_searching (target_id, updated_at);

-- Un token mandado desde segundo plano vive más (CrewFinderBackgroundWindow): la app lo renueva cada ~30 s, no cada 4 s.
ALTER TABLE crew_finder_uwb_tokens ADD COLUMN IF NOT EXISTS background BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
ALTER TABLE crew_finder_uwb_tokens DROP COLUMN IF EXISTS background;
DROP TABLE IF EXISTS crew_finder_searching;
DROP TABLE IF EXISTS crew_finder_background;
