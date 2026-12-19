-- Tope por comprobante (dic 2026): con una misma compra no se publican más entradas de las que dice para esa tanda,
-- sumando todas las cuentas. proof_order_key identifica la compra ("<ticketera>:<orden>" o "sha256:<archivo>", ver
-- domain.ProofOrderKey) y proof_quantity cuántas entradas de la tanda tiene. Solo agrega: las transferencias viejas
-- quedan en NULL y no cuentan para el tope. La tabla es chica (reventa en prueba): el índice va dentro de la
-- transacción.

-- +goose Up
ALTER TABLE transfers
    ADD COLUMN IF NOT EXISTS proof_order_key TEXT,
    ADD COLUMN IF NOT EXISTS proof_quantity INT;

ALTER TABLE transfers DROP CONSTRAINT IF EXISTS transfers_proof_quantity_check;
ALTER TABLE transfers ADD CONSTRAINT transfers_proof_quantity_check CHECK (proof_quantity IS NULL OR proof_quantity >= 1);

-- La consulta del tope (CreatePublished): misma compra y misma tanda, sin mayúsculas.
CREATE INDEX IF NOT EXISTS transfers_proof_order_idx ON transfers (proof_order_key, lower(ticket_tier_name))
    WHERE proof_order_key IS NOT NULL;

-- +goose Down
DROP INDEX IF EXISTS transfers_proof_order_idx;
ALTER TABLE transfers DROP CONSTRAINT IF EXISTS transfers_proof_quantity_check;
ALTER TABLE transfers
    DROP COLUMN IF EXISTS proof_quantity,
    DROP COLUMN IF EXISTS proof_order_key;
