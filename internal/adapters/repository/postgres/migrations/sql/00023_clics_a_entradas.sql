-- Clics al link de entradas (dic 2026). Una fila por cada salida a la ticketera por /r/<evento> de la web. Ver
-- domain/ticket_click.go. No guarda quién es la persona, ni su IP, ni su teléfono: solo el evento, el RRPP que lo trajo
-- (si vino con ?rp=) y la fecha y hora.

-- +goose Up
CREATE TABLE IF NOT EXISTS event_ticket_clicks (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event_id UUID NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    rrpp_id UUID REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_event_ticket_clicks_event ON event_ticket_clicks (event_id, rrpp_id);
CREATE INDEX IF NOT EXISTS idx_event_ticket_clicks_rrpp ON event_ticket_clicks (rrpp_id, event_id) WHERE rrpp_id IS NOT NULL;

-- +goose Down
DROP TABLE IF EXISTS event_ticket_clicks;
