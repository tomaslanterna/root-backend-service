package services

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// Tests de "Mandanos tu evento": envío (KYC + moderación), listado y revisión por un ADMIN.
// Complementan TestEventSubmissionAccess (after_service_test.go).

const adminUser = "55555555-5555-5555-5555-555555555555"

type recordingSubmissionRepo struct {
	ports.EventSubmissionRepository
	created      *domain.EventSubmissionInput
	listMineUser string
	adminStatus  string
	adminLimit   int
	adminOffset  int
	rejected     []string
	published    []string
	similarName  string
	similarLimit int
}

func (r *recordingSubmissionRepo) Create(_ context.Context, _ string, input domain.EventSubmissionInput) (domain.EventSubmission, error) {
	r.created = &input
	return domain.EventSubmission{ID: "sub-1"}, nil
}

func (r *recordingSubmissionRepo) ListMine(_ context.Context, userID string) ([]domain.EventSubmission, error) {
	r.listMineUser = userID
	return []domain.EventSubmission{}, nil
}

func (r *recordingSubmissionRepo) AdminList(_ context.Context, status string, limit, offset int) ([]domain.AdminEventSubmission, error) {
	r.adminStatus, r.adminLimit, r.adminOffset = status, limit, offset
	return nil, nil
}

func (r *recordingSubmissionRepo) Publish(_ context.Context, submissionID, adminID string) (string, error) {
	r.published = append(r.published, submissionID+":"+adminID)
	return "event-1", nil
}

func (r *recordingSubmissionRepo) Reject(_ context.Context, submissionID, adminID, reason string) error {
	r.rejected = append(r.rejected, submissionID+":"+adminID+":"+reason)
	return nil
}

func (r *recordingSubmissionRepo) Similar(_ context.Context, name string, _ *time.Time, limit int) ([]domain.Event, error) {
	r.similarName, r.similarLimit = name, limit
	return []domain.Event{}, nil
}

type capturingModerator struct {
	text string
	err  error
}

func (m *capturingModerator) ValidateContent(_ context.Context, text string) error {
	m.text = text
	return m.err
}

func submissionAccess() fakeAccess {
	return fakeAccess{
		guestUser: adultAccess(false),
		hostUser:  adultAccess(true),
		adminUser: {IsKycVerified: true, Role: " admin "},
	}
}

func validSubmissionInput() domain.EventSubmissionInput {
	lineup := "DJ Uno, DJ Dos"
	return domain.EventSubmissionInput{
		Name: "Fiesta en la rambla", StartsAt: time.Now().Add(72 * time.Hour), VenueName: "Club", VenueAddress: "Calle privada 1234",
		Lineup: &lineup, FlyerKey: "event-submissions/" + hostUser + "/1.jpg", SubmitterRole: "fan", Contact: "+598 99 123 456",
		RightsConfirmed: true,
	}
}

func TestEventSubmissionCreateModeratesOnlyPublicTexts(t *testing.T) {
	repo := &recordingSubmissionRepo{}
	moderator := &capturingModerator{}
	svc := NewEventSubmissionService(repo, submissionAccess())
	UseEventSubmissionModerator(svc, moderator)

	if _, err := svc.Create(context.Background(), hostUser, validSubmissionInput()); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if repo.created == nil {
		t.Fatal("no se guardó el envío")
	}
	for _, public := range []string{"Fiesta en la rambla", "Club", "DJ Uno"} {
		if !strings.Contains(moderator.text, public) {
			t.Fatalf("el moderador debería ver %q: %q", public, moderator.text)
		}
	}
	for _, private := range []string{"Calle privada", "+598"} {
		if strings.Contains(moderator.text, private) {
			t.Fatalf("la dirección y el contacto no se mandan al moderador: %q", moderator.text)
		}
	}
}

func TestEventSubmissionCreateBlockedByModerator(t *testing.T) {
	repo := &recordingSubmissionRepo{}
	svc := NewEventSubmissionService(repo, submissionAccess())
	UseEventSubmissionModerator(svc, &capturingModerator{err: domain.ErrContentPolicyViolation})
	if _, err := svc.Create(context.Background(), hostUser, validSubmissionInput()); !errors.Is(err, domain.ErrContentPolicyViolation) {
		t.Fatalf("se esperaba ErrContentPolicyViolation, vino %v", err)
	}
	if repo.created != nil {
		t.Fatal("un envío bloqueado no se guarda")
	}
}

func TestEventSubmissionCreateRejectsInvalidInputBeforeSaving(t *testing.T) {
	repo := &recordingSubmissionRepo{}
	svc := NewEventSubmissionService(repo, submissionAccess())
	input := validSubmissionInput()
	input.RightsConfirmed = false
	if _, err := svc.Create(context.Background(), hostUser, input); err == nil {
		t.Fatal("sin confirmar derechos debería fallar")
	}
	if repo.created != nil {
		t.Fatal("no debería guardar un envío inválido")
	}
}

func TestEventSubmissionAccessEdgeCases(t *testing.T) {
	repo := &recordingSubmissionRepo{}
	access := submissionAccess()
	access[guestUser] = domain.ViewerAccess{IsKycVerified: true, Unavailable: true}
	svc := NewEventSubmissionService(repo, access)

	if _, err := svc.Create(context.Background(), guestUser, validSubmissionInput()); !errors.Is(err, domain.ErrKycRequired) {
		t.Fatalf("una cuenta no disponible no envía: %v", err)
	}
	if _, err := svc.Create(context.Background(), "66666666-6666-6666-6666-666666666666", validSubmissionInput()); !errors.Is(err, domain.ErrKycRequired) {
		t.Fatalf("un usuario inexistente no envía: %v", err)
	}
	if _, err := svc.Create(context.Background(), "no-uuid", validSubmissionInput()); !errors.Is(err, domain.ErrInvalidID) {
		t.Fatalf("id inválido: %v", err)
	}
	if _, err := NewEventSubmissionService(repo, nil).Create(context.Background(), hostUser, validSubmissionInput()); err == nil {
		t.Fatal("sin repositorio de acceso no se puede enviar")
	}
	if repo.created != nil {
		t.Fatal("ningún caso debería guardar")
	}
	// Un KYC verificado que no es ADMIN no revisa envíos.
	if _, err := svc.AdminList(context.Background(), hostUser, "", 0, 0); !errors.Is(err, domain.ErrAdminRequired) {
		t.Fatalf("solo un ADMIN lista: %v", err)
	}
}

func TestEventSubmissionAdminListDefaultsAndLimits(t *testing.T) {
	repo := &recordingSubmissionRepo{}
	svc := NewEventSubmissionService(repo, submissionAccess())

	if _, err := svc.AdminList(context.Background(), adminUser, "", 0, -5); err != nil {
		t.Fatalf("AdminList: %v", err)
	}
	if repo.adminStatus != domain.SubmissionPending || repo.adminLimit != 50 || repo.adminOffset != 0 {
		t.Fatalf("valores por defecto inesperados: %q %d %d", repo.adminStatus, repo.adminLimit, repo.adminOffset)
	}
	if _, err := svc.AdminList(context.Background(), adminUser, domain.SubmissionRejected, 1000, 20); err != nil {
		t.Fatalf("AdminList: %v", err)
	}
	if repo.adminStatus != domain.SubmissionRejected || repo.adminLimit != 100 || repo.adminOffset != 20 {
		t.Fatalf("tope de página inesperado: %q %d %d", repo.adminStatus, repo.adminLimit, repo.adminOffset)
	}
	var validation *domain.ValidationError
	if _, err := svc.AdminList(context.Background(), adminUser, "deleted", 10, 0); !errors.As(err, &validation) {
		t.Fatalf("un estado desconocido es error de validación: %v", err)
	}
}

func TestEventSubmissionRejectValidatesReasonAndAdmin(t *testing.T) {
	repo := &recordingSubmissionRepo{}
	svc := NewEventSubmissionService(repo, submissionAccess())

	if err := svc.Reject(context.Background(), adminUser, afterIDTest, "   "); err == nil {
		t.Fatal("un motivo vacío debería fallar")
	}
	if err := svc.Reject(context.Background(), adminUser, afterIDTest, strings.Repeat("x", domain.SubmissionReasonMax+1)); err == nil {
		t.Fatal("un motivo demasiado largo debería fallar")
	}
	if err := svc.Reject(context.Background(), adminUser, "no-uuid", "duplicado"); !errors.Is(err, domain.ErrInvalidID) {
		t.Fatalf("id inválido: %v", err)
	}
	if err := svc.Reject(context.Background(), hostUser, afterIDTest, "duplicado"); !errors.Is(err, domain.ErrAdminRequired) {
		t.Fatalf("solo un ADMIN rechaza: %v", err)
	}
	if len(repo.rejected) != 0 {
		t.Fatalf("nada debería llegar al repositorio: %v", repo.rejected)
	}
	if err := svc.Reject(context.Background(), adminUser, afterIDTest, "  ya está publicado  "); err != nil {
		t.Fatalf("Reject: %v", err)
	}
	if len(repo.rejected) != 1 || repo.rejected[0] != afterIDTest+":"+adminUser+":ya está publicado" {
		t.Fatalf("rechazo inesperado: %v", repo.rejected)
	}
}

func TestEventSubmissionPublishValidatesID(t *testing.T) {
	repo := &recordingSubmissionRepo{}
	svc := NewEventSubmissionService(repo, submissionAccess())
	if _, err := svc.Publish(context.Background(), adminUser, "no-uuid"); !errors.Is(err, domain.ErrInvalidID) {
		t.Fatalf("id inválido: %v", err)
	}
	if id, err := svc.Publish(context.Background(), adminUser, afterIDTest); err != nil || id != "event-1" {
		t.Fatalf("Publish: %q %v", id, err)
	}
	if len(repo.published) != 1 || repo.published[0] != afterIDTest+":"+adminUser {
		t.Fatalf("publicación inesperada: %v", repo.published)
	}
}

func TestEventSubmissionListMineValidatesID(t *testing.T) {
	repo := &recordingSubmissionRepo{}
	svc := NewEventSubmissionService(repo, submissionAccess())
	if _, err := svc.ListMine(context.Background(), "x"); !errors.Is(err, domain.ErrInvalidID) {
		t.Fatalf("id inválido: %v", err)
	}
	if _, err := svc.ListMine(context.Background(), guestUser); err != nil || repo.listMineUser != guestUser {
		t.Fatalf("ListMine: %v (%q)", err, repo.listMineUser)
	}
}

func TestEventSubmissionSimilarTrimsAndTruncates(t *testing.T) {
	repo := &recordingSubmissionRepo{}
	svc := NewEventSubmissionService(repo, submissionAccess())
	if _, err := svc.Similar(context.Background(), "  ñu ", nil); err != nil || repo.similarName != "" {
		t.Fatalf("dos letras no buscan: %v %q", err, repo.similarName)
	}
	long := strings.Repeat("á", domain.SubmissionNameMax+30)
	if _, err := svc.Similar(context.Background(), "  "+long+"  ", nil); err != nil {
		t.Fatal(err)
	}
	if got := len([]rune(repo.similarName)); got != domain.SubmissionNameMax || repo.similarLimit != domain.SimilarEventsMax {
		t.Fatalf("nombre de %d runas y límite %d", got, repo.similarLimit)
	}
}

type recordingReminderRepo struct{ checkouts, opens int }

func (r *recordingReminderRepo) Checkout(context.Context, string, string) error {
	r.checkouts++
	return nil
}

func (r *recordingReminderRepo) OpenReminder(context.Context, string, string) (*domain.EventBadge, error) {
	r.opens++
	return &domain.EventBadge{}, nil
}

func TestReviewReminderServiceValidatesIDs(t *testing.T) {
	repo := &recordingReminderRepo{}
	svc := NewReviewReminderService(repo)
	if err := svc.Checkout(context.Background(), guestUser, "no-uuid"); !errors.Is(err, domain.ErrInvalidSurvey) {
		t.Fatalf("Checkout con id inválido: %v", err)
	}
	if _, err := svc.OpenReminder(context.Background(), guestUser, "no-uuid"); !errors.Is(err, domain.ErrInvalidSurvey) {
		t.Fatalf("OpenReminder con id inválido: %v", err)
	}
	if repo.checkouts != 0 || repo.opens != 0 {
		t.Fatal("ids inválidos no llegan al repositorio")
	}
	if err := svc.Checkout(context.Background(), guestUser, eventIDTest); err != nil || repo.checkouts != 1 {
		t.Fatalf("Checkout: %v", err)
	}
	if badge, err := svc.OpenReminder(context.Background(), guestUser, eventIDTest); err != nil || badge == nil || repo.opens != 1 {
		t.Fatalf("OpenReminder: %v", err)
	}
}
