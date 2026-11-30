package domain

import (
	"errors"
	"strings"
	"time"
)

var (
	// ErrInvalidUsername: alias con formato inválido o reservado.
	ErrInvalidUsername = errors.New("invalid username")
	// ErrUsernameTaken: el alias ya es de otra cuenta.
	ErrUsernameTaken = errors.New("username is already taken")
	// ErrInvalidDob: fecha de nacimiento que no es YYYY-MM-DD o está en el futuro.
	ErrInvalidDob = errors.New("invalid date of birth")
	// ErrInvalidEmail: email vacío o con formato imposible.
	ErrInvalidEmail = errors.New("invalid email")
	// ErrIdentityLocked: con la identidad verificada (KYC), fecha de nacimiento, documento y país no se cambian.
	ErrIdentityLocked = errors.New("identity is verified")
)

// reservedUsernames chocan con rutas de la API o de la web (/users/me, /settings...) o confunden (admin, root).
var reservedUsernames = map[string]bool{
	"me": true, "admin": true, "root": true, "soporte": true, "support": true, "settings": true, "search": true,
	"login": true, "register": true, "check-username": true, "null": true, "undefined": true, "usuario": true,
}

// NormalizeUsername deja el alias como se guarda: sin espacios alrededor y en minúsculas.
func NormalizeUsername(username string) string { return strings.ToLower(strings.TrimSpace(username)) }

// ValidUsername: 3 a 30 caracteres a-z, 0-9, punto o guion bajo, que no empiece ni termine con punto, no reservado
// y sin el prefijo de las cuentas eliminadas. Se aplica solo a alias nuevos: los existentes no se tocan.
func ValidUsername(username string) bool {
	if len(username) < 3 || len(username) > 30 || reservedUsernames[username] || strings.HasPrefix(username, "eliminado_") {
		return false
	}
	if strings.HasPrefix(username, ".") || strings.HasSuffix(username, ".") {
		return false
	}
	for _, r := range username {
		if !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9') && r != '.' && r != '_' {
			return false
		}
	}
	return true
}

// ValidDob acepta YYYY-MM-DD de una fecha pasada y razonable (después de 1900).
func ValidDob(dob string, now time.Time) bool {
	parsed, err := time.Parse("2006-01-02", strings.TrimSpace(dob))
	return err == nil && parsed.Year() >= 1900 && parsed.Before(now)
}
