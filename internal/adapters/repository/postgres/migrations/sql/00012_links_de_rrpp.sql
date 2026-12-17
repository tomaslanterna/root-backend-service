-- Links de RRPP (?rp=<alias>): quién trajo a cada persona. Ver domain/rrpp_referral.go.
-- rrpp_event_referrals: el "voy" a un evento que llegó por el link de un RRPP. Gana el primero (la clave es evento +
-- persona) y no se borra si la persona saca el "voy", así un RRPP no le "roba" a otro la persona que ya trajo.
-- rrpp_signup_referrals: la cuenta nueva que se creó después de entrar por el link de un RRPP.

-- +goose Up
CREATE TABLE IF NOT EXISTS rrpp_event_referrals (
    event_id UUID NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    rrpp_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (event_id, user_id),
    CHECK (user_id <> rrpp_id)
);
CREATE INDEX IF NOT EXISTS idx_rrpp_event_referrals_rrpp ON rrpp_event_referrals (rrpp_id, event_id);

CREATE TABLE IF NOT EXISTS rrpp_signup_referrals (
    user_id UUID PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    rrpp_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    event_id UUID REFERENCES events(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (user_id <> rrpp_id)
);
CREATE INDEX IF NOT EXISTS idx_rrpp_signup_referrals_rrpp ON rrpp_signup_referrals (rrpp_id, created_at DESC);

-- +goose Down
DROP TABLE IF EXISTS rrpp_signup_referrals;
DROP TABLE IF EXISTS rrpp_event_referrals;
