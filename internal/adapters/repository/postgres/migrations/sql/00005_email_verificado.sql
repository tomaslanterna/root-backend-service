-- Email verificado (arreglo S11, "toma de cuenta por pre-registro"). Hasta ahora el registro con email no lo
-- verificaba y el login con Google/Apple entraba a la cuenta que ya tuviera ese email: alguien podía registrar el
-- email de otra persona con su contraseña y seguir entrando después de que la dueña entrara con Google.
-- email_verified_at se marca al entrar con Google/Apple y al completar "olvidé mi contraseña". Si Google/Apple
-- entran a una cuenta con contraseña y email sin verificar, se anula la contraseña y se cierran sus sesiones.

-- +goose Up
ALTER TABLE users ADD COLUMN IF NOT EXISTS email_verified_at TIMESTAMPTZ;

-- Las cuentas creadas con Google o Apple ya tienen el email verificado por el proveedor. Las de contraseña quedan
-- sin verificar: se verifican solas la próxima vez que entren con Google/Apple o recuperen la contraseña.
-- +goose StatementBegin
DO $$
BEGIN
	IF EXISTS (SELECT 1 FROM information_schema.columns
	           WHERE table_schema = current_schema() AND table_name = 'users' AND column_name = 'password_hash') THEN
		EXECUTE $q$UPDATE users SET email_verified_at = NOW()
		           WHERE email_verified_at IS NULL AND password_hash IN ('[GOOGLE_AUTH]', '[APPLE_AUTH]')$q$;
	END IF;
	IF to_regclass('apple_identities') IS NOT NULL THEN
		EXECUTE $q$UPDATE users SET email_verified_at = NOW()
		           WHERE email_verified_at IS NULL AND id IN (SELECT user_id FROM apple_identities)$q$;
	END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
-- Sin bajada: la columna es aditiva y borrarla perdería qué emails están verificados.
