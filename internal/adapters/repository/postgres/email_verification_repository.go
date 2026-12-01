package postgres

import (
	"context"
	"database/sql"
	"errors"

	"root-backend-service/internal/core/domain"
)

// VerifyEmailFromProvider marca el email de la cuenta como verificado porque Google o Apple lo confirmaron.
// Si la cuenta tenía contraseña y el email todavía no estaba verificado, esa contraseña la pudo haber puesto otra
// persona que registró el email antes que su dueña: se reemplaza por providerMarker (deja de servir para entrar),
// se sube session_version (se cierran todas las sesiones abiertas) y se borran los dispositivos de push, igual que
// al recuperar la contraseña. Devuelve passwordRemoved=true en ese caso.
func (r *PasswordRecoveryRepository) VerifyEmailFromProvider(ctx context.Context, userID, providerMarker string) (bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	var verified bool
	var passwordHash string
	err = tx.QueryRowContext(ctx, `SELECT email_verified_at IS NOT NULL, COALESCE(password_hash, '')
		FROM users WHERE id = $1::uuid FOR UPDATE`, userID).Scan(&verified, &passwordHash)
	if errors.Is(err, sql.ErrNoRows) {
		return false, domain.ErrUserNotFound
	}
	if err != nil {
		return false, err
	}
	if verified {
		return false, nil
	}

	removePassword := hasRealPassword(passwordHash)
	if removePassword {
		if _, err := tx.ExecContext(ctx, `UPDATE users SET email_verified_at = NOW(), password_hash = $2,
			session_version = session_version + 1, updated_at = NOW() WHERE id = $1::uuid`, userID, providerMarker); err != nil {
			return false, err
		}
		// Los registros de push están atados a la sesión (como en ResetPassword).
		if _, err := tx.ExecContext(ctx, `DELETE FROM push_devices WHERE user_id = $1::uuid`, userID); err != nil {
			return false, err
		}
	} else if _, err := tx.ExecContext(ctx, `UPDATE users SET email_verified_at = NOW(), updated_at = NOW()
		WHERE id = $1::uuid`, userID); err != nil {
		return false, err
	}
	return removePassword, tx.Commit()
}

// hasRealPassword distingue una contraseña (hash bcrypt) de los marcadores de cuentas de Google/Apple
// ("[GOOGLE_AUTH]", "[APPLE_AUTH]") o de una cuenta sin contraseña.
func hasRealPassword(hash string) bool {
	return hash != "" && hash[0] != '['
}
