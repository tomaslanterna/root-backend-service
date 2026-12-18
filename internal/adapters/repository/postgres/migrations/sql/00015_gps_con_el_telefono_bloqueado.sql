-- "Buscar a la crew" con el teléfono bloqueado, segunda etapa (dic 2026): GPS en segundo plano. Durante una fiesta con
-- "voy" y con "compartir en las fiestas" activado, la app nativa de iOS sigue leyendo el GPS con el permiso "Cuando se
-- usa la app" (indicador azul, nunca "Siempre") y manda la lectura en POST /v1/finder/background.
-- Ver domain/crew_finder_background.go.

-- +goose Up
-- La última lectura llegó desde segundo plano (teléfono bloqueado): comparte, pero no tiene la pantalla abierta (no
-- cuenta como "live").
ALTER TABLE crew_finder_locations ADD COLUMN IF NOT EXISTS background BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
ALTER TABLE crew_finder_locations DROP COLUMN IF EXISTS background;
