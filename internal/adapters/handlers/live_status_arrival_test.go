package handlers

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// live-status manda desde cuándo cuentan tus pasos (tu llegada) y, si ya llegaste y estás afuera, los pasos guardados:
// con eso la app se pone al día al reabrirla lejos del lugar.

type arrivalEventService struct {
	ports.EventService
	atVenue    *domain.Event
	today      *domain.Event
	arrival    *domain.DanceArrival
	arrivalErr error
	asked      []string
}

func (s *arrivalEventService) GetLiveEventStatus(context.Context, string, float64, float64) (*domain.Event, int, error) {
	if s.atVenue == nil {
		return nil, 0, sql.ErrNoRows
	}
	return s.atVenue, 120, nil
}

func (s *arrivalEventService) GetTodayGoingEvent(context.Context, string) (*domain.Event, error) {
	if s.today == nil {
		return nil, sql.ErrNoRows
	}
	return s.today, nil
}

func (s *arrivalEventService) GetDanceArrival(_ context.Context, userID, eventID string) (*domain.DanceArrival, error) {
	s.asked = append(s.asked, userID+"/"+eventID)
	return s.arrival, s.arrivalErr
}

func liveStatus(t *testing.T, svc ports.EventService) map[string]interface{} {
	t.Helper()
	rec := httptest.NewRecorder()
	NewEventHandler(svc, nil, nil).GetLiveEventStatus(rec, visibilityRequest(http.MethodGet, "/v1/events/live-status?lat=-34.9&lng=-56.2", "user-1", "", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("live-status respondió %d: %s", rec.Code, rec.Body.String())
	}
	return decodeBody(t, rec)
}

func TestLiveStatusAtVenueSendsArrival(t *testing.T) {
	arrived := time.Date(2026, 12, 6, 20, 51, 57, 0, time.FixedZone("UY", -3*3600))
	svc := &arrivalEventService{atVenue: &domain.Event{ID: "party"}, arrival: &domain.DanceArrival{
		ArrivedAt: arrived, CountFrom: arrived.Add(-ports.DanceArrivalLookback), Steps: 999,
	}}
	body := liveStatus(t, svc)
	if body["arrivedAt"] != "2026-12-06T23:51:57Z" || body["countFrom"] != "2026-12-06T22:51:57Z" {
		t.Fatalf("arrivedAt = %v, countFrom = %v", body["arrivedAt"], body["countFrom"])
	}
	// En el lugar, los pasos son los que devolvió live-status (no los de la consulta de llegada).
	if body["userSteps"] != float64(120) || body["isAtVenue"] != true {
		t.Fatalf("respuesta = %+v", body)
	}
	if len(svc.asked) != 1 || svc.asked[0] != "user-1/party" {
		t.Fatalf("consultó la llegada de %v", svc.asked)
	}
}

func TestLiveStatusAwayAfterArrivingSendsArrivalAndSavedSteps(t *testing.T) {
	arrived := time.Date(2026, 12, 6, 23, 51, 57, 0, time.UTC)
	svc := &arrivalEventService{today: &domain.Event{ID: "party"}, arrival: &domain.DanceArrival{
		ArrivedAt: arrived, CountFrom: time.Date(2026, 12, 6, 19, 0, 0, 0, time.UTC), Steps: 10715,
	}}
	body := liveStatus(t, svc)
	if body["isAtVenue"] != false || body["attendanceConfirmed"] != false {
		t.Fatalf("afuera no puede quedar en el lugar: %+v", body)
	}
	if body["arrivedAt"] != "2026-12-06T23:51:57Z" || body["countFrom"] != "2026-12-06T19:00:00Z" || body["userSteps"] != float64(10715) {
		t.Fatalf("falta la llegada o los pasos guardados: %+v", body)
	}
}

func TestLiveStatusAwayWithoutArrivingHasNoArrival(t *testing.T) {
	for name, svc := range map[string]*arrivalEventService{
		"nunca llegó":   {today: &domain.Event{ID: "party"}},
		"falla la base": {today: &domain.Event{ID: "party"}, arrivalErr: sql.ErrConnDone},
	} {
		body := liveStatus(t, svc)
		if body["arrivedAt"] != nil || body["countFrom"] != nil || body["userSteps"] != float64(0) {
			t.Fatalf("%s: %+v", name, body)
		}
	}
}

func TestSyncStepsAfterThePartyIsConflict(t *testing.T) {
	svc := &rankingDanceService{syncErr: ports.ErrDanceEventClosed}
	rec := httptest.NewRecorder()
	(&DanceHandler{danceService: svc}).SyncSteps(rec, visibilityRequest(http.MethodPost, "/v1/dance/sync", "user-1", `{"eventId":"e1","stepsCount":10}`, nil))
	if rec.Code != http.StatusConflict {
		t.Fatalf("fiesta cerrada respondió %d", rec.Code)
	}
}
