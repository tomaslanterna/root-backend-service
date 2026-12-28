-- Que nadie reciba tu ubicación por meterte en su crew (dic 2026). Con "compartir con todas mis crews" activado, una
-- crew donde te sumó alguien que no seguís queda afuera hasta que lo actives ahí a mano. Esas filas de
-- crew_finder_auto_share_optout llevan added_by_other = TRUE: a diferencia de las que apagaste vos, no se olvidan al
-- volver a activar "todas mis crews".

-- +goose Up
ALTER TABLE crew_finder_auto_share_optout ADD COLUMN IF NOT EXISTS added_by_other BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
ALTER TABLE crew_finder_auto_share_optout DROP COLUMN IF EXISTS added_by_other;
