package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"root-backend-service/internal/core/domain"

	"github.com/google/uuid"
)

// googleUser devuelve la cuenta del email de un token de Google ya validado, o la crea si no existe.
//
// Antes: una cuenta suspendida volvía a entrar con Google (Login y Apple sí lo rechazan), un token sin claim
// "email" hacía panic, y cualquier error de la base se tomaba como "no existe" e intentaba crear otra cuenta.
func (s *authService) googleUser(ctx context.Context, claims map[string]interface{}) (*domain.User, error) {
	email, _ := claims["email"].(string)
	email = strings.TrimSpace(email)
	if email == "" {
		return nil, errors.New("invalid google token")
	}
	name, _ := claims["name"].(string)
	picture, _ := claims["picture"].(string)

	user, err := s.userRepo.GetUserByEmail(ctx, email)
	switch {
	case err == nil && user != nil:
		if user.Unavailable() {
			return nil, domain.ErrAccountUnavailable
		}
		if err := s.verifyProviderEmail(ctx, user, "[GOOGLE_AUTH]"); err != nil {
			return nil, err
		}
		return user, nil
	case err != nil && !errors.Is(err, sql.ErrNoRows) && !errors.Is(err, domain.ErrUserNotFound):
		return nil, fmt.Errorf("looking up google user: %w", err)
	}

	now := time.Now()
	// IsPrivate: las cuentas nuevas nacen privadas (Emil, 26/12); se cambia en Configuración.
	user = &domain.User{
		ID:            uuid.New().String(),
		Email:         email,
		Name:          name,
		Username:      s.uniqueUsername(ctx, strings.Split(email, "@")[0]),
		PasswordHash:  "[GOOGLE_AUTH]",
		Role:          "USER",
		AvatarURL:     &picture,
		Followers:     []string{},
		Following:     []string{},
		IsKycVerified: false,
		IsPrivate:     true,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := s.userRepo.CreateUser(ctx, user); err != nil {
		return nil, err
	}
	if err := s.verifyProviderEmail(ctx, user, "[GOOGLE_AUTH]"); err != nil {
		return nil, err
	}
	return user, nil
}
