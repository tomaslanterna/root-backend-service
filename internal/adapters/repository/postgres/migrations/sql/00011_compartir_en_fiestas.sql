-- "Compartir en las fiestas" (PUT /v1/crews/{id}/finder/auto): quien lo activa en una crew comparte su ubicación
-- con ella cada vez que abre la app durante una fiesta con "voy" (POST /v1/finder/auto-share), sin entrar a
-- "Buscar a la crew". Ver domain/crew_finder.go.

-- +goose Up
CREATE TABLE IF NOT EXISTS crew_finder_auto_share (
    squad_id UUID NOT NULL REFERENCES squads(id) ON DELETE CASCADE,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (squad_id, user_id)
);
CREATE INDEX IF NOT EXISTS idx_crew_finder_auto_share_user ON crew_finder_auto_share (user_id);

-- +goose Down
DROP TABLE IF EXISTS crew_finder_auto_share;
