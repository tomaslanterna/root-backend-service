-- Qué leyó cada teléfono en la puesta al día de pasos de después de la fiesta (POST /v1/dance/catch-up, dic 2026): para
-- entender los casos en que en Salud hay más pasos que en root. Solo cantidades y el horario leído; se borra a los 90 días
-- (ports.DanceStepReportMaxAge) y con la cuenta. No la usa ningún ranking.

-- +goose Up
CREATE TABLE IF NOT EXISTS dance_step_reports (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    event_id UUID NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    window_from TIMESTAMPTZ NOT NULL,
    window_to TIMESTAMPTZ NOT NULL,
    -- total_steps: lo que mandó la app. health_steps: HealthKit / Health Connect; sensor_steps: podómetro (NULL = no se
    -- pudo leer, o una app que no lo manda).
    total_steps INTEGER NOT NULL CHECK (total_steps >= 0),
    health_steps INTEGER CHECK (health_steps >= 0),
    sensor_steps INTEGER CHECK (sensor_steps >= 0),
    -- Los pasos de dance_sessions antes y después de esta lectura.
    steps_before INTEGER NOT NULL,
    steps_after INTEGER NOT NULL,
    platform TEXT CHECK (platform IN ('ios', 'android')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS dance_step_reports_user_event_idx ON dance_step_reports (user_id, event_id);
CREATE INDEX IF NOT EXISTS dance_step_reports_event_idx ON dance_step_reports (event_id);
CREATE INDEX IF NOT EXISTS dance_step_reports_created_idx ON dance_step_reports (created_at);

-- +goose Down
DROP TABLE IF EXISTS dance_step_reports;
