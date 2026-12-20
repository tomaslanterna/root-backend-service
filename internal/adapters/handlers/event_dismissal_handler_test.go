package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"root-backend-service/internal/core/domain"
)

type dismissalRepoStub struct {
	user, event, source string
	undone              bool
	dismissErr          error
	upcoming            []string
	signals             domain.DismissalSignals
}

func (s *dismissalRepoStub) Dismiss(_ context.Context, userID, eventID, source string) error {
	s.user, s.event, s.source = userID, eventID, source
	return s.dismissErr
}
func (s *dismissalRepoStub) Undo(_ context.Context, userID, eventID string) error {
	s.user, s.event, s.undone = userID, eventID, true
	return nil
}
func (s *dismissalRepoStub) ListUpcoming(_ context.Context, _ string, _ int) ([]string, error) {
	return s.upcoming, nil
}
func (s *dismissalRepoStub) Signals(_ context.Context, _ string) (domain.DismissalSignals, error) {
	return s.signals, nil
}

const dismissEventID = "6f1c7a64-6c0e-4f55-9d6a-3f4b1f0f4b8a"

func TestDismissEventSavesSource(t *testing.T) {
	repo := &dismissalRepoStub{}
	h := NewEventHandler(&eventServiceStub{}, nil, nil)
	h.UseDismissals(repo)
	rec := httptest.NewRecorder()
	h.DismissEvent(rec, visibilityRequest(http.MethodPost, "/v1/events/x/dismiss", "user-1", `{"source":"featured"}`, map[string]string{"id": dismissEventID}))
	if rec.Code != http.StatusNoContent || repo.user != "user-1" || repo.event != dismissEventID || repo.source != "featured" {
		t.Fatalf("%d %+v", rec.Code, repo)
	}

	// Sin cuerpo vale "menu"; un origen desconocido es 400; un id que no es UUID es 400.
	rec = httptest.NewRecorder()
	h.DismissEvent(rec, visibilityRequest(http.MethodPost, "/v1/events/x/dismiss", "user-1", "", map[string]string{"id": dismissEventID}))
	if rec.Code != http.StatusNoContent || repo.source != "menu" {
		t.Fatalf("sin cuerpo: %d %q", rec.Code, repo.source)
	}
	rec = httptest.NewRecorder()
	h.DismissEvent(rec, visibilityRequest(http.MethodPost, "/v1/events/x/dismiss", "user-1", `{"source":"swipe"}`, map[string]string{"id": dismissEventID}))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("source inválido: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.DismissEvent(rec, visibilityRequest(http.MethodPost, "/v1/events/x/dismiss", "user-1", "", map[string]string{"id": "fiesta-slug"}))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("slug: %d", rec.Code)
	}
	repo.dismissErr = domain.ErrDismissEventNotFound
	rec = httptest.NewRecorder()
	h.DismissEvent(rec, visibilityRequest(http.MethodPost, "/v1/events/x/dismiss", "user-1", "", map[string]string{"id": dismissEventID}))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("no existe: %d", rec.Code)
	}
}

func TestUndoAndListDismissedEvents(t *testing.T) {
	repo := &dismissalRepoStub{upcoming: []string{"b", "a"}}
	h := NewEventHandler(&eventServiceStub{}, nil, nil)
	h.UseDismissals(repo)
	rec := httptest.NewRecorder()
	h.UndoDismissEvent(rec, visibilityRequest(http.MethodDelete, "/v1/events/x/dismiss", "user-1", "", map[string]string{"id": dismissEventID}))
	if rec.Code != http.StatusNoContent || !repo.undone {
		t.Fatalf("undo: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ListDismissedEvents(rec, visibilityRequest(http.MethodGet, "/v1/events/dismissed", "user-1", "", nil))
	var body struct {
		EventIDs []string `json:"eventIds"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK || len(body.EventIDs) != 2 || body.EventIDs[0] != "b" {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

func TestFeaturedSkipsDismissedAndLowersSimilar(t *testing.T) {
	techno, house := "Hard Techno", "House"
	service := &eventServiceStub{featured: []domain.Event{
		{ID: "a", Genre: &techno}, {ID: "b", Genre: &techno}, {ID: "c", Genre: &house},
	}}
	h := NewEventHandler(service, nil, nil)
	h.UseDismissals(&dismissalRepoStub{signals: domain.NewDismissalSignals([]string{"a"}, []string{techno})})
	rec := httptest.NewRecorder()
	h.GetFeaturedEvents(rec, visibilityRequest(http.MethodGet, "/v1/events/featured", "user-1", "", nil))
	var body struct {
		Data []domain.Event `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if len(body.Data) != 2 || body.Data[0].ID != "c" || body.Data[1].ID != "b" {
		t.Fatalf("orden: %+v", body.Data)
	}
	if rec.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal("con sesión la respuesta no se cachea")
	}

	// Sin sesión no se toca nada.
	rec = httptest.NewRecorder()
	h.GetFeaturedEvents(rec, httptest.NewRequest(http.MethodGet, "/v1/events/featured", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Data) != 3 {
		t.Fatalf("sin sesión: %s", rec.Body.String())
	}
}
