package auth

import (
	"context"
	"errors"
	"testing"

	"root-backend-service/internal/core/domain"
)

type fakeEmailVerifier struct {
	calls   []string
	removed bool
	err     error
}

func (f *fakeEmailVerifier) VerifyEmailFromProvider(_ context.Context, userID, marker string) (bool, error) {
	f.calls = append(f.calls, userID+" "+marker)
	return f.removed, f.err
}

type fakeSessionCache struct {
	emailTestSessions
	invalidated []string
}

type emailTestSessions struct{}

func (emailTestSessions) GetPasswordAndSessionVersion(context.Context, string) (string, int64, error) {
	return "", 0, nil
}
func (emailTestSessions) GetSessionVersion(context.Context, string) (int64, error) { return 0, nil }

func (c *fakeSessionCache) Invalidate(userID string) { c.invalidated = append(c.invalidated, userID) }

// Entrar con Google a una cuenta que alguien registró con contraseña sin verificar el email anula esa contraseña
// y olvida la versión de sesión en caché (para que la sesión nueva salga con la versión nueva).
func TestGoogleLoginVerifiesEmailAndRemovesPreRegisteredPassword(t *testing.T) {
	user := &domain.User{ID: "u1", Email: "victima@gmail.com", PasswordHash: "$2a$10$hash-del-atacante"}
	cache := &fakeSessionCache{}
	svc := NewAuthService(&googleTestRepo{user: user}, cache)
	verifier := &fakeEmailVerifier{removed: true}
	svc.SetEmailVerifier(verifier)

	got, err := svc.googleUser(context.Background(), map[string]interface{}{"email": "victima@gmail.com"})
	if err != nil {
		t.Fatal(err)
	}
	if len(verifier.calls) != 1 || verifier.calls[0] != "u1 [GOOGLE_AUTH]" {
		t.Fatalf("verifier calls = %v", verifier.calls)
	}
	if got.PasswordHash != "[GOOGLE_AUTH]" {
		t.Fatalf("password hash not replaced in memory: %q", got.PasswordHash)
	}
	if len(cache.invalidated) != 1 || cache.invalidated[0] != "u1" {
		t.Fatalf("session cache not invalidated: %v", cache.invalidated)
	}
}

func TestGoogleLoginNewAccountIsVerified(t *testing.T) {
	repo := &googleTestRepo{}
	svc := NewAuthService(repo)
	verifier := &fakeEmailVerifier{}
	svc.SetEmailVerifier(verifier)
	if _, err := svc.googleUser(context.Background(), map[string]interface{}{"email": "nueva@gmail.com"}); err != nil {
		t.Fatal(err)
	}
	if repo.created == nil || len(verifier.calls) != 1 {
		t.Fatalf("new google account not marked verified: created=%v calls=%v", repo.created != nil, verifier.calls)
	}
}

// Si no se puede marcar el email, no se entra (no queda una sesión emitida sobre una cuenta que podría ser ajena).
func TestGoogleLoginFailsIfVerificationFails(t *testing.T) {
	svc := NewAuthService(&googleTestRepo{user: &domain.User{ID: "u1", Email: "a@b.com"}})
	svc.SetEmailVerifier(&fakeEmailVerifier{err: errors.New("db down")})
	if _, err := svc.googleUser(context.Background(), map[string]interface{}{"email": "a@b.com"}); err == nil {
		t.Fatal("expected error")
	}
}

func TestPlaceholderEmailsAreNotVerified(t *testing.T) {
	svc := NewAuthService(&googleTestRepo{})
	verifier := &fakeEmailVerifier{}
	svc.SetEmailVerifier(verifier)
	if err := svc.verifyProviderEmail(context.Background(), &domain.User{ID: "u1", Email: "apple+abc@privaterelay.invalid"}, "[APPLE_AUTH]"); err != nil {
		t.Fatal(err)
	}
	if len(verifier.calls) != 0 {
		t.Fatalf("placeholder email verified: %v", verifier.calls)
	}
}
