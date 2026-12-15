-- "Buscar a la crew" en la fiesta (/v1/crews/{id}/finder): la última ubicación que comparte cada integrante con la
-- pantalla abierta y los tokens de Nearby Interaction (UWB) que se pasan entre pares. Ver domain/crew_finder.go.
-- Lo vencido (30 min la ubicación, 30 s los tokens) se ignora al leer y se borra en cada envío de la crew.

-- +goose Up
CREATE TABLE IF NOT EXISTS crew_finder_locations (
    squad_id UUID NOT NULL REFERENCES squads(id) ON DELETE CASCADE,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    latitude DOUBLE PRECISION,
    longitude DOUBLE PRECISION,
    accuracy_m REAL,
    -- located_at: cuándo se tomó la lectura de GPS (NULL si todavía no hubo una buena).
    located_at TIMESTAMPTZ,
    -- updated_at: último envío desde la pantalla, haya o no ubicación nueva.
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (squad_id, user_id),
    CONSTRAINT crew_finder_locations_coords_check CHECK (
        (latitude IS NULL AND longitude IS NULL AND accuracy_m IS NULL AND located_at IS NULL)
        OR (latitude BETWEEN -90 AND 90 AND longitude BETWEEN -180 AND 180 AND accuracy_m > 0 AND located_at IS NOT NULL)
    )
);

-- Discovery token de Nearby Interaction que from_user generó para hablar con to_user (base64, opaco para el backend).
CREATE TABLE IF NOT EXISTS crew_finder_uwb_tokens (
    squad_id UUID NOT NULL REFERENCES squads(id) ON DELETE CASCADE,
    from_user UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    to_user UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token TEXT NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (squad_id, from_user, to_user),
    CONSTRAINT crew_finder_uwb_tokens_pair_check CHECK (from_user <> to_user)
);

-- +goose Down
DROP TABLE IF EXISTS crew_finder_uwb_tokens;
DROP TABLE IF EXISTS crew_finder_locations;
