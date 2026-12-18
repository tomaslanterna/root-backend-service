-- Reventa de entradas con Mercado Pago Split (dic 2026): el vendedor conecta su cuenta de Mercado Pago, el pago se
-- crea a su nombre y root se lleva solo su comisión (marketplace_fee). Plan en docs/plan-transferencias-mp-split.md
-- de root-web-app. Esta migración solo agrega: no toca ni mueve datos de las transferencias que ya existen.

-- +goose Up

-- Estados válidos de una transferencia. NEGOTIATING es el "reservada" del flujo viejo (start-deal) y queda hasta que
-- lo reemplace RESERVED.
ALTER TABLE transfers DROP CONSTRAINT IF EXISTS transfers_status_check;
ALTER TABLE transfers ADD CONSTRAINT transfers_status_check CHECK (status IN (
    'AVAILABLE', 'NEGOTIATING', 'RESERVED', 'PAYMENT_PENDING', 'PAID', 'TICKET_SENT', 'COMPLETED',
    'DISPUTED', 'REFUNDED', 'CHARGEBACK', 'CANCELLED'
));

-- Lo que hace falta para cobrar con split. Todo opcional: las transferencias viejas no lo tienen.
ALTER TABLE transfers
    ADD COLUMN IF NOT EXISTS currency TEXT,
    ADD COLUMN IF NOT EXISTS face_value NUMERIC(12, 2),
    ADD COLUMN IF NOT EXISTS ticket_tier_name TEXT,
    ADD COLUMN IF NOT EXISTS service_fee NUMERIC(12, 2),
    ADD COLUMN IF NOT EXISTS marketplace_fee NUMERIC(12, 2),
    ADD COLUMN IF NOT EXISTS delivery_method TEXT,
    ADD COLUMN IF NOT EXISTS ticketera TEXT,
    ADD COLUMN IF NOT EXISTS proof_file_key TEXT,
    ADD COLUMN IF NOT EXISTS reserved_until TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS delivery_due_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS auto_complete_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS seller_account_id UUID;

ALTER TABLE transfers DROP CONSTRAINT IF EXISTS transfers_currency_check;
ALTER TABLE transfers ADD CONSTRAINT transfers_currency_check CHECK (currency IS NULL OR currency IN ('UYU', 'USD'));
ALTER TABLE transfers DROP CONSTRAINT IF EXISTS transfers_delivery_method_check;
ALTER TABLE transfers ADD CONSTRAINT transfers_delivery_method_check CHECK (delivery_method IS NULL OR delivery_method IN ('nominal', 'file'));
ALTER TABLE transfers DROP CONSTRAINT IF EXISTS transfers_amounts_check;
ALTER TABLE transfers ADD CONSTRAINT transfers_amounts_check CHECK (
    (face_value IS NULL OR face_value > 0)
    AND (service_fee IS NULL OR service_fee >= 0)
    AND (marketplace_fee IS NULL OR marketplace_fee >= 0)
);

-- Para los trabajos programados: reservas vencidas, entregas vencidas y cierres automáticos.
CREATE INDEX IF NOT EXISTS transfers_reserved_until_idx ON transfers (reserved_until) WHERE reserved_until IS NOT NULL;
CREATE INDEX IF NOT EXISTS transfers_delivery_due_idx ON transfers (delivery_due_at) WHERE delivery_due_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS transfers_auto_complete_idx ON transfers (auto_complete_at) WHERE auto_complete_at IS NOT NULL;

-- Cuenta de Mercado Pago que conectó cada vendedor por OAuth. Los tokens van cifrados (internal/services/secretbox):
-- nunca en claro en la base. Una cuenta por persona y por proveedor, y una cuenta de Mercado Pago no se comparte.
CREATE TABLE IF NOT EXISTS payment_accounts (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider TEXT NOT NULL CHECK (provider IN ('mercadopago')),
    provider_user_id TEXT NOT NULL,
    country TEXT NOT NULL,
    access_token_enc TEXT NOT NULL,
    refresh_token_enc TEXT,
    expires_at TIMESTAMPTZ,
    live_mode BOOLEAN NOT NULL,
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'expired', 'revoked')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT payment_accounts_user_provider_key UNIQUE (user_id, provider),
    CONSTRAINT payment_accounts_provider_user_key UNIQUE (provider, provider_user_id)
);

-- Tokens por vencer, para renovarlos.
CREATE INDEX IF NOT EXISTS payment_accounts_expires_idx ON payment_accounts (expires_at) WHERE status = 'active';

ALTER TABLE transfers DROP CONSTRAINT IF EXISTS transfers_seller_account_fkey;
ALTER TABLE transfers ADD CONSTRAINT transfers_seller_account_fkey
    FOREIGN KEY (seller_account_id) REFERENCES payment_accounts(id) ON DELETE SET NULL;

-- Cada pago de Mercado Pago de una transferencia, tal como lo confirmó la API (consultado con el token del vendedor).
CREATE TABLE IF NOT EXISTS payments (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    transfer_id VARCHAR NOT NULL REFERENCES transfers(id),
    provider TEXT NOT NULL CHECK (provider IN ('mercadopago')),
    provider_payment_id TEXT NOT NULL,
    -- La cuenta del vendedor a la que entró el pago. provider_user_id queda aunque la cuenta se borre, para reembolsar.
    seller_account_id UUID REFERENCES payment_accounts(id) ON DELETE SET NULL,
    provider_user_id TEXT NOT NULL,
    status TEXT NOT NULL,
    status_detail TEXT,
    amount NUMERIC(12, 2) NOT NULL CHECK (amount > 0),
    currency TEXT NOT NULL,
    provider_fee NUMERIC(12, 2),
    marketplace_fee NUMERIC(12, 2),
    raw JSONB,
    approved_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT payments_provider_payment_key UNIQUE (provider, provider_payment_id)
);

CREATE INDEX IF NOT EXISTS payments_transfer_idx ON payments (transfer_id);

-- Reembolsos pedidos a Mercado Pago (no entregó a tiempo, disputa, pago que llegó tarde). requested_by NULL: el sistema.
CREATE TABLE IF NOT EXISTS refunds (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    payment_id UUID NOT NULL REFERENCES payments(id),
    provider_refund_id TEXT,
    amount NUMERIC(12, 2) NOT NULL CHECK (amount > 0),
    reason TEXT NOT NULL,
    requested_by UUID REFERENCES users(id) ON DELETE SET NULL,
    idempotency_key TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'failed')),
    error TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT refunds_idempotency_key UNIQUE (idempotency_key)
);

CREATE UNIQUE INDEX IF NOT EXISTS refunds_provider_refund_idx ON refunds (provider_refund_id) WHERE provider_refund_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS refunds_payment_idx ON refunds (payment_id);

-- Notificaciones del webhook: se guardan primero (una sola vez cada una) y se procesan aparte.
CREATE TABLE IF NOT EXISTS payment_webhook_events (
    id BIGSERIAL PRIMARY KEY,
    provider TEXT NOT NULL,
    topic TEXT NOT NULL,
    resource_id TEXT NOT NULL,
    action TEXT NOT NULL DEFAULT '',
    provider_user_id TEXT,
    request_id TEXT,
    received_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    processed_at TIMESTAMPTZ,
    attempts INTEGER NOT NULL DEFAULT 0,
    last_error TEXT,
    CONSTRAINT payment_webhook_events_key UNIQUE (provider, topic, resource_id, action)
);

CREATE INDEX IF NOT EXISTS payment_webhook_events_pending_idx ON payment_webhook_events (received_at) WHERE processed_at IS NULL;

-- Disputas: el comprador abre, el vendedor responde y un ADMIN resuelve (reembolso o liberar). Una abierta por vez.
CREATE TABLE IF NOT EXISTS transfer_disputes (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    transfer_id VARCHAR NOT NULL REFERENCES transfers(id),
    opened_by UUID NOT NULL REFERENCES users(id),
    reason TEXT NOT NULL,
    buyer_evidence TEXT[] NOT NULL DEFAULT '{}',
    seller_reply TEXT,
    seller_evidence TEXT[] NOT NULL DEFAULT '{}',
    seller_reply_due_at TIMESTAMPTZ,
    resolution TEXT CHECK (resolution IN ('refund', 'release')),
    resolution_note TEXT,
    resolved_by UUID REFERENCES users(id),
    resolved_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT transfer_disputes_resolution_check CHECK ((resolution IS NULL) = (resolved_at IS NULL))
);

CREATE UNIQUE INDEX IF NOT EXISTS transfer_disputes_open_idx ON transfer_disputes (transfer_id) WHERE resolved_at IS NULL;

-- +goose Down
DROP TABLE IF EXISTS transfer_disputes;
DROP TABLE IF EXISTS payment_webhook_events;
DROP TABLE IF EXISTS refunds;
DROP TABLE IF EXISTS payments;
ALTER TABLE transfers DROP CONSTRAINT IF EXISTS transfers_seller_account_fkey;
DROP TABLE IF EXISTS payment_accounts;
DROP INDEX IF EXISTS transfers_auto_complete_idx;
DROP INDEX IF EXISTS transfers_delivery_due_idx;
DROP INDEX IF EXISTS transfers_reserved_until_idx;
ALTER TABLE transfers DROP CONSTRAINT IF EXISTS transfers_amounts_check;
ALTER TABLE transfers DROP CONSTRAINT IF EXISTS transfers_delivery_method_check;
ALTER TABLE transfers DROP CONSTRAINT IF EXISTS transfers_currency_check;
ALTER TABLE transfers
    DROP COLUMN IF EXISTS seller_account_id,
    DROP COLUMN IF EXISTS auto_complete_at,
    DROP COLUMN IF EXISTS delivery_due_at,
    DROP COLUMN IF EXISTS reserved_until,
    DROP COLUMN IF EXISTS proof_file_key,
    DROP COLUMN IF EXISTS ticketera,
    DROP COLUMN IF EXISTS delivery_method,
    DROP COLUMN IF EXISTS marketplace_fee,
    DROP COLUMN IF EXISTS service_fee,
    DROP COLUMN IF EXISTS ticket_tier_name,
    DROP COLUMN IF EXISTS face_value,
    DROP COLUMN IF EXISTS currency;
ALTER TABLE transfers DROP CONSTRAINT IF EXISTS transfers_status_check;
