package auth

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"google.golang.org/api/idtoken"
)

type authService struct {
	userRepo        ports.UserRepository
	sessions        ports.SessionRepository
	apple           ports.AppleAuthClient
	appleIdentities ports.AppleIdentityRepository
	emailVerifier   ports.EmailVerifier
}

// SetEmailVerifier activa el control de email verificado en los logins con Google y Apple (ver verifyProviderEmail).
func (s *authService) SetEmailVerifier(v ports.EmailVerifier) {
	s.emailVerifier = v
}

// verifyProviderEmail se llama cuando Google o Apple confirman que la persona es dueña del email de la cuenta. La
// marca como verificada; si había una contraseña puesta sin verificar el email (alguien pudo registrar ese email
// antes que su dueña), la anula y cierra todas las sesiones abiertas. Después se emite la sesión nueva de quien
// acaba de entrar, así que hay que olvidar la versión de sesión en caché antes.
func (s *authService) verifyProviderEmail(ctx context.Context, user *domain.User, providerMarker string) error {
	if s.emailVerifier == nil || user == nil || strings.HasSuffix(strings.ToLower(user.Email), ".invalid") {
		return nil
	}
	removed, err := s.emailVerifier.VerifyEmailFromProvider(ctx, user.ID, providerMarker)
	if err != nil {
		return fmt.Errorf("verifying email: %w", err)
	}
	if removed {
		log.Printf("cuenta %s: email verificado por %s; se anuló una contraseña puesta sin verificar el email y se cerraron sus sesiones", user.ID, providerMarker)
		user.PasswordHash = providerMarker
		if cache, ok := s.sessions.(interface{ Invalidate(string) }); ok {
			cache.Invalidate(user.ID)
		}
	}
	return nil
}

// MinJWTSecretBytes es el largo recomendado para el secreto HS256 de las sesiones.
const MinJWTSecretBytes = 32

var errMissingJWTSecret = errors.New("JWT_SECRET is not configured")

// CheckJWTSecret se llama al arrancar el servidor. Devuelve error si falta JWT_SECRET (el servidor no
// debe arrancar) y weak=true si es más corto que MinJWTSecretBytes (se avisa en el log, no se corta,
// para no invalidar las sesiones de un deploy que ya usa un secreto corto).
func CheckJWTSecret() (weak bool, err error) {
	secret := os.Getenv("JWT_SECRET")
	if strings.TrimSpace(secret) == "" {
		return false, errMissingJWTSecret
	}
	return len(secret) < MinJWTSecretBytes, nil
}

func NewAuthService(repo ports.UserRepository, sessions ...ports.SessionRepository) *authService {
	s := &authService{userRepo: repo}
	if len(sessions) > 0 {
		s.sessions = sessions[0]
	}
	return s
}

func (s *authService) Login(ctx context.Context, email, password string) (string, *domain.User, error) {
	user, err := s.userRepo.GetUserByEmail(ctx, email)
	if err != nil || user == nil || user.Unavailable() {
		return "", nil, errors.New("invalid credentials")
	}
	var version int64
	if s.sessions != nil {
		// Read the password and version in ONE snapshot, so a concurrent reset
		// cannot sign a fresh session using a previously valid password.
		user.PasswordHash, version, err = s.sessions.GetPasswordAndSessionVersion(ctx, user.ID)
		if err != nil {
			return "", nil, errors.New("invalid credentials")
		}
	}

	// Validate password
	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)); err != nil {
		return "", nil, errors.New("invalid credentials")
	}

	// Generate JWT
	secret := os.Getenv("JWT_SECRET")
	if secret == "" {
		// Sin secreto no se firma nada: antes se usaba uno fijo y cualquiera podía fabricar tokens.
		return "", nil, errMissingJWTSecret
	}

	claims := jwt.MapClaims{
		"sub":            user.ID,
		"role":           user.Role,
		"exp":            time.Now().Add(time.Hour * 168).Unix(),
		"sessionVersion": version,
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	tokenString, err := token.SignedString([]byte(secret))
	if err != nil {
		return "", nil, err
	}

	return tokenString, user, nil
}

func (s *authService) Register(ctx context.Context, name, username, email, password, termsVersion string, dob *string, documentID *string, country *string) (*domain.User, error) {
	if strings.TrimSpace(termsVersion) == "" {
		return nil, domain.ErrTermsNotAccepted
	}
	if err := ValidatePassword(password); err != nil {
		return nil, err
	}
	name = domain.NormalizeFullName(name)
	if !domain.IsFullName(name) {
		return nil, domain.ErrInvalidFullName
	}
	username = domain.NormalizeUsername(username)
	if !domain.ValidUsername(username) {
		return nil, domain.ErrInvalidUsername
	}
	email = strings.TrimSpace(email)
	if len(email) > 254 || !strings.Contains(email, "@") || strings.ContainsAny(email, " \t\r\n") {
		return nil, domain.ErrInvalidEmail
	}
	if dob != nil && strings.TrimSpace(*dob) != "" && !domain.ValidDob(*dob, time.Now()) {
		return nil, domain.ErrInvalidDob
	}
	// 1. Validate if user already exists
	_, err := s.userRepo.GetUserByEmail(ctx, email)
	if err == nil {
		return nil, errors.New("user already exists with this email")
	}
	// Antes un alias repetido chocaba con el UNIQUE de la base y respondía 500.
	if existing, err := s.userRepo.GetUserByUsername(ctx, username); err == nil && existing != nil {
		return nil, domain.ErrUsernameTaken
	}

	// 2. Rol: siempre USER. Los roles ADMIN y RRPP se asignan a mano, nunca desde el registro.
	role := "USER"

	// 3. Hash Password
	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}

	// 4. Create User Model
	now := time.Now()
	// IsPrivate: las cuentas nuevas nacen privadas (Emil, 26/12); se cambia en Configuración.
	user := &domain.User{
		ID:              uuid.New().String(),
		Email:           email,
		Name:            name,
		Username:        username,
		PasswordHash:    string(hashedPassword),
		Role:            role,
		Dob:             dob,
		DocumentID:      documentID,
		Country:         country,
		Followers:       []string{},
		Following:       []string{},
		IsKycVerified:   false,
		IsPrivate:       true,
		CreatedAt:       now,
		UpdatedAt:       now,
		TermsAcceptedAt: &now,
		TermsVersion:    &termsVersion,
	}

	// 5. Save to DB
	if err := s.userRepo.CreateUser(ctx, user); err != nil {
		return nil, err
	}

	return user, nil
}

func (s *authService) GoogleLogin(ctx context.Context, idToken string) (string, *domain.User, error) {
	// 1. Verify the token with Google. Con una audiencia vacía, idtoken.Validate NO la revisa y aceptaba un token
	// emitido para cualquier otra app: siempre se valida contra al menos un client ID (ver googleAudiences).
	audiences := googleAudiences()
	var payload *idtoken.Payload
	var err error
	for _, audience := range audiences {
		if payload, err = idtoken.Validate(ctx, idToken, audience); err == nil {
			break
		}
	}
	if err != nil || payload == nil {
		return "", nil, errors.New("invalid google token")
	}
	// Solo emails que Google verificó: con uno sin verificar se podía entrar a la cuenta root de ese email.
	if verified, _ := payload.Claims["email_verified"].(bool); !verified {
		return "", nil, errors.New("invalid google token")
	}

	// 2-3. Buscar o crear la cuenta (ver googleUser)
	user, err := s.googleUser(ctx, payload.Claims)
	if err != nil {
		return "", nil, err
	}

	// 4. Generate our JWT
	tokenString, err := s.issueSession(ctx, user)
	if err != nil {
		return "", nil, err
	}
	return tokenString, user, nil
}

// DefaultGoogleClientID es el client ID web de Google de root (el mismo que usan la web, iOS y Android como
// serverClientId: los tokens llegan con esta audiencia). No es secreto: está en el código de la web. Se usa si
// GOOGLE_CLIENT_ID no está configurado, para que el login con Google siga andando y revise la audiencia igual.
const DefaultGoogleClientID = "964994558509-vbrduu76ftkdq80ms9f464ol3cujbgp3.apps.googleusercontent.com"

// googleAudiences son los client IDs de Google aceptados: GOOGLE_CLIENT_ID (o DefaultGoogleClientID si falta) y,
// opcionalmente, otros separados por coma en GOOGLE_CLIENT_IDS (por ejemplo, el client de iOS si algún día el
// token llega con esa audiencia).
func googleAudiences() []string {
	primary := strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_ID"))
	if primary == "" {
		primary = DefaultGoogleClientID
	}
	audiences := []string{primary}
	for _, raw := range strings.Split(os.Getenv("GOOGLE_CLIENT_IDS"), ",") {
		if audience := strings.TrimSpace(raw); audience != "" && audience != primary {
			audiences = append(audiences, audience)
		}
	}
	return audiences
}

// LogGoogleLoginConfig deja en el log de arranque con qué client IDs se valida el login con Google.
func LogGoogleLoginConfig() {
	if strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_ID")) == "" {
		log.Printf("ℹ️ GOOGLE_CLIENT_ID no está configurado: el login con Google valida contra el client ID web por defecto (%s)", DefaultGoogleClientID)
	}
	log.Printf("Login con Google: audiencias aceptadas %v", googleAudiences())
}

// issueSession firma el JWT de root para la cuenta (login con Google o Apple), con su versión de sesión vigente.
func (s *authService) issueSession(ctx context.Context, user *domain.User) (string, error) {
	var version int64
	if s.sessions != nil {
		var err error
		version, err = s.sessions.GetSessionVersion(ctx, user.ID)
		if err != nil {
			return "", errors.New("could not create session")
		}
	}
	secret := os.Getenv("JWT_SECRET")
	if secret == "" {
		return "", errMissingJWTSecret
	}
	claims := jwt.MapClaims{
		"sub":            user.ID,
		"role":           user.Role,
		"exp":            time.Now().Add(time.Hour * 168).Unix(),
		"sessionVersion": version,
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
}

// uniqueUsername arma un alias libre a partir de base (minúsculas, solo letras, números, punto y guion bajo).
func (s *authService) uniqueUsername(ctx context.Context, base string) string {
	base = strings.ToLower(strings.TrimSpace(base))
	var b strings.Builder
	for _, r := range base {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' {
			b.WriteRune(r)
		}
	}
	base = b.String()
	if base == "" {
		base = "raver"
	}
	username := base
	for suffix := 1; ; suffix++ {
		if _, err := s.userRepo.GetUserByUsername(ctx, username); err != nil {
			// Error means user not found, which is good (unique)
			return username
		}
		username = fmt.Sprintf("%s%d", base, suffix)
	}
}

func (s *authService) ValidateSession(ctx context.Context, userID string, version int64) error {
	if s.sessions == nil {
		return nil
	}
	current, err := s.sessions.GetSessionVersion(ctx, userID)
	// Una versión distinta puede ser un valor viejo del caché (por ejemplo, un login justo después de cambiar la
	// contraseña): se confirma contra la base antes de rechazar.
	if err == nil && current != version {
		if fresh, ok := s.sessions.(freshSessionReader); ok {
			current, err = fresh.GetFreshSessionVersion(ctx, userID)
		}
	}
	if err != nil && sessionCheckTimedOut(ctx, err) {
		return fmt.Errorf("%w: %w", domain.ErrSessionUnavailable, err)
	}
	if err != nil || current != version {
		return domain.ErrInvalidSession
	}
	return nil
}

// sessionCheckTimedOut distingue "la base no contestó a tiempo" (deadline del pedido, espera del pool) de una
// sesión inválida. Con el deadline vencido lib/pq puede devolver su propio error ("canceling statement"), por eso
// también se mira el contexto.
func sessionCheckTimedOut(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}
