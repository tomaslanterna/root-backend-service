-- "Que tu crew te encuentre en las fiestas" con un solo sí para todas tus crews (PUT /v1/finder/auto-share,
-- dic 2026). crew_finder_auto_share_all: quien lo activó para todas sus crews (también las que se sumen después).
-- crew_finder_auto_share_optout: crews donde, con eso activado, lo apagó a mano. Una crew comparte si tiene su fila
-- en crew_finder_auto_share, o si el usuario lo activó para todas y no la apagó (crewFinderAutoSQL).

-- +goose Up
CREATE TABLE IF NOT EXISTS crew_finder_auto_share_all (
    user_id UUID PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS crew_finder_auto_share_optout (
    squad_id UUID NOT NULL REFERENCES squads(id) ON DELETE CASCADE,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (squad_id, user_id)
);

-- +goose Down
DROP TABLE IF EXISTS crew_finder_auto_share_optout;
DROP TABLE IF EXISTS crew_finder_auto_share_all;
