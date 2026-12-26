package auth

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

type googleTestRepo struct {
	ports.UserRepository
	user    *domain.User
	findErr error
	created *domain.User
}

func (r *googleTestRepo) GetUserByEmail(context.Context, string) (*domain.User, error) {
	if r.findErr != nil {
		return nil, r.findErr
	}
	if r.user == nil {
		return nil, sql.ErrNoRows
	}
	return r.user, nil
}

func (r *googleTestRepo) GetUserByUsername(context.Context, string) (*domain.User, error) {
	return nil, sql.ErrNoRows
}

func (r *googleTestRepo) CreateUser(_ context.Context, u *domain.User) error {
	r.created = u
	return nil
}

func TestGoogleUserRejectsSuspendedAccount(t *testing.T) {
	now := time.Now()
	repo := &googleTestRepo{user: &domain.User{ID: "u1", Email: "a@b.com", SuspendedAt: &now}}
	_, err := NewAuthService(repo).googleUser(context.Background(), map[string]interface{}{"email": "a@b.com"})
	if !errors.Is(err, domain.ErrAccountUnavailable) {
		t.Fatalf("suspended account logged in: %v", err)
	}
}

func TestGoogleUserMissingEmailDoesNotPanic(t *testing.T) {
	_, err := NewAuthService(&googleTestRepo{}).googleUser(context.Background(), map[string]interface{}{})
	if err == nil {
		t.Fatal("token without email accepted")
	}
}

func TestGoogleUserDatabaseErrorDoesNotCreateAccount(t *testing.T) {
	repo := &googleTestRepo{findErr: errors.New("connection refused")}
	if _, err := NewAuthService(repo).googleUser(context.Background(), map[string]interface{}{"email": "a@b.com"}); err == nil {
		t.Fatal("database error ignored")
	}
	if repo.created != nil {
		t.Fatal("created a duplicate account on a database error")
	}
}

func TestGoogleUserCreatesNewAccount(t *testing.T) {
	repo := &googleTestRepo{}
	u, err := NewAuthService(repo).googleUser(context.Background(), map[string]interface{}{"email": "Nuevo.Raver@gmail.com", "name": "N"})
	if err != nil || repo.created == nil || u.Username != "nuevo.raver" || !u.IsPrivate {
		t.Fatalf("unexpected: user=%+v err=%v", u, err)
	}
}
