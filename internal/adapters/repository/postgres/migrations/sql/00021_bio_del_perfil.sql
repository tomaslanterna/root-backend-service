-- Bio del perfil (dic 2026): texto corto que cada uno escribe en Configuración. NULL = sin bio.
-- Hasta 150 caracteres (domain.MaxBioLength). Solo agrega una columna nullable: no reescribe la tabla ni toca filas.

-- +goose Up
ALTER TABLE users ADD COLUMN IF NOT EXISTS bio TEXT;
ALTER TABLE users DROP CONSTRAINT IF EXISTS users_bio_check;
-- NOT VALID: no recorre las filas existentes (todas tienen NULL); igual se aplica a cada INSERT/UPDATE.
ALTER TABLE users ADD CONSTRAINT users_bio_check CHECK (bio IS NULL OR char_length(bio) <= 150) NOT VALID;

-- +goose Down
ALTER TABLE users DROP CONSTRAINT IF EXISTS users_bio_check;
ALTER TABLE users DROP COLUMN IF EXISTS bio;
