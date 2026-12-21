-- Link de entradas por RRPP (dic 2026): cada RRPP oficial de un evento carga su propio link de la ticketera desde
-- Ajustes. Es el que abre "Ir a la ticketera" en su hoja del detalle del evento; sin él se usa events.ticket_url.
-- Ver domain/event_rrpp.go. Solo agrega una columna nullable: no reescribe la tabla ni toca filas.

-- +goose Up
ALTER TABLE event_rrpps ADD COLUMN IF NOT EXISTS ticket_url TEXT;
ALTER TABLE event_rrpps DROP CONSTRAINT IF EXISTS event_rrpps_ticket_url_check;
-- NOT VALID: no recorre las filas existentes (todas tienen NULL); igual se aplica a cada INSERT/UPDATE.
ALTER TABLE event_rrpps ADD CONSTRAINT event_rrpps_ticket_url_check
    CHECK (ticket_url IS NULL OR (ticket_url LIKE 'https://%' AND char_length(ticket_url) <= 2048)) NOT VALID;

-- +goose Down
ALTER TABLE event_rrpps DROP CONSTRAINT IF EXISTS event_rrpps_ticket_url_check;
ALTER TABLE event_rrpps DROP COLUMN IF EXISTS ticket_url;
