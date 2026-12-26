package user

import (
	"context"
	"errors"
	"strings"
	"testing"

	"root-backend-service/internal/core/domain"
)

// Tests de edición de perfil, foto, intereses, términos y solicitudes de seguimiento.

// profileUsers agrega a fakeUsers lo que usa la edición de perfil.
type profileUsers struct {
	*fakeUsers
	saved        *domain.User
	saveErr      error
	avatar       string
	interests    []string
	termsVersion string
}

func newProfileUsers(users ...*domain.User) *profileUsers {
	return &profileUsers{fakeUsers: newFakeUsers(users...)}
}

func (p *profileUsers) GetUserByID(_ context.Context, id string) (*domain.User, error) {
	if u := p.byID(id); u != nil {
		copied := *u
		return &copied, nil
	}
	return nil, domain.ErrUserNotFound
}

func (p *profileUsers) UpdateUser(_ context.Context, u *domain.User) error {
	if p.saveErr != nil {
		return p.saveErr
	}
	p.saved = u
	return nil
}

func (p *profileUsers) UpdateAvatar(_ context.Context, _ string, avatar string) error {
	p.avatar = avatar
	return nil
}

func (p *profileUsers) SetInterests(_ context.Context, _ string, genres []string) error {
	p.interests = genres
	return nil
}

func (p *profileUsers) AcceptTerms(_ context.Context, _ string, version string) error {
	p.termsVersion = version
	return nil
}

type countingModerator struct {
	calls int
	err   error
}

func (m *countingModerator) ValidateContent(context.Context, string) error {
	m.calls++
	return m.err
}

func TestUpdateUserLowercasesAndChecksUsername(t *testing.T) {
	ana := &domain.User{ID: "ana", Username: "ana", Name: "Ana Pérez"}
	bruno := &domain.User{ID: "bruno", Username: "bruno"}
	repo := newProfileUsers(ana, bruno)
	svc := NewUserService(repo)

	if _, err := svc.UpdateUser(context.Background(), "ana", "", "BRUNO", "", "", "", nil); err == nil || err.Error() != "username is already taken" {
		t.Fatalf("se esperaba username ocupado, vino %v", err)
	}
	if repo.saved != nil {
		t.Fatal("no debería guardar")
	}

	user, err := svc.UpdateUser(context.Background(), "ana", "", "AnaBaila", "", "", "", nil)
	if err != nil {
		t.Fatalf("UpdateUser: %v", err)
	}
	if user.Username != "anabaila" || repo.saved.Username != "anabaila" {
		t.Fatalf("el username se guarda en minúsculas: %q", repo.saved.Username)
	}

	// Mismo username en otra capitalización: no es "ocupado" por sí mismo.
	if _, err := svc.UpdateUser(context.Background(), "ana", "", "ANA", "", "", "", nil); err != nil {
		t.Fatalf("volver a mandar el propio username no debería fallar: %v", err)
	}
}

func TestUpdateUserValidatesAndModeratesName(t *testing.T) {
	ana := &domain.User{ID: "ana", Username: "ana", Name: "Ana Pérez"}
	repo := newProfileUsers(ana)
	moderator := &countingModerator{}
	svc := NewUserService(repo)
	UseModerator(svc, moderator)

	if _, err := svc.UpdateUser(context.Background(), "ana", "Ana", "", "", "", "", nil); !errors.Is(err, domain.ErrInvalidFullName) {
		t.Fatalf("un nombre sin apellido debería fallar: %v", err)
	}
	if _, err := svc.UpdateUser(context.Background(), "ana", "Ana Pérez", "", "", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if moderator.calls != 0 {
		t.Fatalf("un nombre sin cambios no pasa por el moderador (llamadas: %d)", moderator.calls)
	}
	if _, err := svc.UpdateUser(context.Background(), "ana", "Ana Gómez", "", "", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if moderator.calls != 1 || repo.saved.Name != "Ana Gómez" {
		t.Fatalf("nombre nuevo moderado y guardado: llamadas=%d nombre=%q", moderator.calls, repo.saved.Name)
	}

	moderator.err = domain.ErrContentPolicyViolation
	repo.saved = nil
	if _, err := svc.UpdateUser(context.Background(), "ana", "Nombre Feo", "", "", "", "", nil); !errors.Is(err, domain.ErrContentPolicyViolation) || repo.saved != nil {
		t.Fatalf("nombre bloqueado: err=%v guardado=%v", err, repo.saved)
	}
}

func TestUpdateUserOnlyOverwritesFieldsThatCome(t *testing.T) {
	dob, doc, country := "1990-01-01", "1234567-8", "UY"
	ana := &domain.User{ID: "ana", Username: "ana", Name: "Ana Pérez", Dob: &dob, DocumentID: &doc, Country: &country}
	repo := newProfileUsers(ana)
	svc := NewUserService(repo)

	if _, err := svc.UpdateUser(context.Background(), "ana", "", "", "", "", "AR", nil); err != nil {
		t.Fatal(err)
	}
	saved := repo.saved
	if saved.Name != "Ana Pérez" || saved.Username != "ana" || *saved.Dob != dob || *saved.DocumentID != doc || *saved.Country != "AR" {
		t.Fatalf("campos vacíos no deberían pisar los guardados: %+v", saved)
	}
}

func TestUpdateUserErrors(t *testing.T) {
	repo := newProfileUsers(&domain.User{ID: "ana", Username: "ana"})
	svc := NewUserService(repo)
	if _, err := svc.UpdateUser(context.Background(), "nadie", "", "", "", "", "", nil); !errors.Is(err, domain.ErrUserNotFound) {
		t.Fatalf("usuario inexistente: %v", err)
	}
	repo.saveErr = errors.New("db down")
	if _, err := svc.UpdateUser(context.Background(), "ana", "", "", "", "", "UY", nil); err == nil {
		t.Fatal("se esperaba el error al guardar")
	}
}

func TestUpdateAvatarReturnsUpdatedUser(t *testing.T) {
	repo := newProfileUsers(&domain.User{ID: "ana", Username: "ana"})
	user, err := NewUserService(repo).UpdateAvatar(context.Background(), "ana", "avatars/ana.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if repo.avatar != "avatars/ana.jpg" || user.AvatarURL == nil || *user.AvatarURL != "avatars/ana.jpg" {
		t.Fatalf("avatar inesperado: repo=%q user=%v", repo.avatar, user.AvatarURL)
	}
	if _, err := NewUserService(repo).UpdateAvatar(context.Background(), "nadie", "x.jpg"); err == nil {
		t.Fatal("usuario inexistente debería fallar")
	}
}

func TestSetInterestsNormalizesBeforeSaving(t *testing.T) {
	repo := newProfileUsers(&domain.User{ID: "ana", Username: "ana"})
	svc := NewUserService(repo)
	if _, err := svc.SetInterests(context.Background(), "ana", []string{"no-es-un-genero-real-xyz"}); err == nil {
		t.Fatal("un género desconocido debería fallar")
	}
	if repo.interests != nil {
		t.Fatal("no debería guardar intereses inválidos")
	}
	saved, err := svc.SetInterests(context.Background(), "ana", []string{})
	if err != nil {
		t.Fatalf("lista vacía (\"ninguno\"): %v", err)
	}
	if len(saved) != len(repo.interests) {
		t.Fatalf("devuelve lo guardado: %v vs %v", saved, repo.interests)
	}
}

func TestAcceptTermsUsesCurrentVersion(t *testing.T) {
	repo := newProfileUsers(&domain.User{ID: "ana", Username: "ana"})
	if err := NewUserService(repo).AcceptTerms(context.Background(), "ana"); err != nil {
		t.Fatal(err)
	}
	if repo.termsVersion != domain.CurrentTermsVersion {
		t.Fatalf("versión aceptada = %q", repo.termsVersion)
	}
}

func TestFollowRequestsAcceptAndRejectRequireAPendingRequest(t *testing.T) {
	ana := &domain.User{ID: "ana", Username: "ana", IsPrivate: true}
	bruno := &domain.User{ID: "bruno", Username: "bruno"}
	repo := newProfileUsers(ana, bruno)
	svc := NewUserService(repo)
	ctx := context.Background()

	if err := svc.AcceptFollowRequest(ctx, "ana", "bruno"); !errors.Is(err, domain.ErrFollowRequestNotFound) {
		t.Fatalf("aceptar sin solicitud: %v", err)
	}
	if err := svc.RejectFollowRequest(ctx, "ana", "bruno"); !errors.Is(err, domain.ErrFollowRequestNotFound) {
		t.Fatalf("rechazar sin solicitud: %v", err)
	}
	if err := svc.AcceptFollowRequest(ctx, "ana", "nadie"); !errors.Is(err, domain.ErrUserNotFound) {
		t.Fatalf("solicitante inexistente: %v", err)
	}

	repo.requests[[2]string{"bruno", "ana"}] = true
	if err := svc.RejectFollowRequest(ctx, "ana", "bruno"); err != nil {
		t.Fatal(err)
	}
	if contains(ana.Followers, "bruno") || repo.requests[[2]string{"bruno", "ana"}] {
		t.Fatal("rechazar borra la solicitud sin seguir")
	}

	repo.requests[[2]string{"bruno", "ana"}] = true
	if err := svc.AcceptFollowRequest(ctx, "ana", "bruno"); err != nil {
		t.Fatal(err)
	}
	if !contains(ana.Followers, "bruno") || repo.requests[[2]string{"bruno", "ana"}] {
		t.Fatalf("aceptar convierte la solicitud en seguimiento: %v", ana.Followers)
	}
}

func TestUpdateUserLocksVerifiedIdentity(t *testing.T) {
	dob, doc, country := "2000-01-01", "12345678", "UY"
	ana := &domain.User{ID: "ana", Username: "ana", Name: "Ana Pérez", IsKycVerified: true, Dob: &dob, DocumentID: &doc, Country: &country}
	repo := newProfileUsers(ana)
	svc := NewUserService(repo)
	for _, c := range [][3]string{{"1990-01-01", "", ""}, {"", "87654321", ""}, {"", "", "AR"}} {
		if _, err := svc.UpdateUser(context.Background(), "ana", "", "", c[0], c[1], c[2], nil); !errors.Is(err, domain.ErrIdentityLocked) {
			t.Fatalf("change %v: expected ErrIdentityLocked, got %v", c, err)
		}
	}
	// Mandar los mismos datos (la app reenvía el formulario completo) no es un cambio.
	if _, err := svc.UpdateUser(context.Background(), "ana", "", "", dob, doc, "uy", nil); err != nil {
		t.Fatalf("same data should pass: %v", err)
	}
	// Sin KYC se puede cambiar, pero la fecha tiene que ser válida.
	bruno := &domain.User{ID: "bruno", Username: "bruno", Name: "Bruno Díaz"}
	svc = NewUserService(newProfileUsers(bruno))
	if _, err := svc.UpdateUser(context.Background(), "bruno", "", "", "17/05/2000", "", "", nil); !errors.Is(err, domain.ErrInvalidDob) {
		t.Fatalf("expected ErrInvalidDob, got %v", err)
	}
	if _, err := svc.UpdateUser(context.Background(), "bruno", "", "me", "", "", "", nil); !errors.Is(err, domain.ErrInvalidUsername) {
		t.Fatalf("expected ErrInvalidUsername, got %v", err)
	}
}

func TestRemoveAvatarClearsPhotoAndReturnsPrevious(t *testing.T) {
	old := "avatars/ana/1.jpg"
	repo := newProfileUsers(&domain.User{ID: "ana", Username: "ana", AvatarURL: &old})
	repo.avatar = old
	user, previous, err := NewUserService(repo).RemoveAvatar(context.Background(), "ana")
	if err != nil {
		t.Fatal(err)
	}
	if repo.avatar != "" || user.AvatarURL != nil || previous != old {
		t.Fatalf("repo=%q user=%v previous=%q", repo.avatar, user.AvatarURL, previous)
	}
	if _, _, err := NewUserService(repo).RemoveAvatar(context.Background(), "nadie"); !errors.Is(err, domain.ErrUserNotFound) {
		t.Fatalf("usuario inexistente: err = %v", err)
	}
}

func TestUpdateUserBio(t *testing.T) {
	old := "Techno"
	ana := &domain.User{ID: "ana", Username: "ana", Name: "Ana Pérez", Bio: &old}
	repo := newProfileUsers(ana)
	svc := NewUserService(repo)
	moderator := &countingModerator{}
	UseModerator(svc, moderator)
	update := func(bio *string) (*domain.User, error) {
		repo.saved = nil
		return svc.UpdateUser(context.Background(), "ana", "", "", "", "", "", bio)
	}
	text := func(s string) *string { return &s }

	// Sin bio en el pedido, o igual a la guardada, queda como estaba y no se vuelve a moderar.
	for _, bio := range []*string{nil, text(" Techno ")} {
		if user, err := update(bio); err != nil || user.Bio == nil || *user.Bio != old || moderator.calls != 0 {
			t.Fatalf("bio = %v, err = %v, moderaciones = %d", user, err, moderator.calls)
		}
	}
	if user, err := update(text("  House   y mate ")); err != nil || *user.Bio != "House y mate" || moderator.calls != 1 {
		t.Fatalf("bio nueva: %v, %v, moderaciones = %d", user, err, moderator.calls)
	}
	// Vacía la borra, sin moderar.
	if user, err := update(text("  ")); err != nil || user.Bio != nil || repo.saved == nil || moderator.calls != 1 {
		t.Fatalf("bio vacía: %v, %v", user, err)
	}
	if _, err := update(text(strings.Repeat("a", domain.MaxBioLength+1))); !errors.Is(err, domain.ErrBioTooLong) || repo.saved != nil {
		t.Fatalf("larga: err = %v", err)
	}
	moderator.err = domain.ErrContentPolicyViolation
	if _, err := update(text("algo feo")); !errors.Is(err, domain.ErrContentPolicyViolation) || repo.saved != nil {
		t.Fatalf("moderada: err = %v", err)
	}
}
