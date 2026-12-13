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

type bootstrapEventService struct {
	arrivalEventService
	upcoming    []domain.Event
	upcomingErr error
	within      time.Duration
}

func (s *bootstrapEventService) ListUpcomingGoingEvents(_ context.Context, _ string, within time.Duration) ([]domain.Event, error) {
	s.within = within
	return s.upcoming, s.upcomingErr
}

type bootstrapDanceService struct {
	ports.DanceService
	items []ports.DanceCatchUp
	err   error
}

func (s *bootstrapDanceService) PendingCatchUps(context.Context, string) ([]ports.DanceCatchUp, error) {
	return s.items, s.err
}

func bootstrap(t *testing.T, events ports.EventService, dance ports.DanceService, query string) (int, map[string]interface{}) {
	t.Helper()
	rec := httptest.NewRecorder()
	NewAppHandler(NewEventHandler(events, nil, nil), dance).Bootstrap(rec, visibilityRequest(http.MethodGet, "/v1/app/bootstrap"+query, "user-1", "", nil))
	if rec.Code != http.StatusOK {
		return rec.Code, nil
	}
	return rec.Code, decodeBody(t, rec)
}

func TestBootstrapJoinsLiveStatusUpcomingAndCatchUps(t *testing.T) {
	lat, lng := -34.9, -56.2
	events := &bootstrapEventService{
		arrivalEventService: arrivalEventService{atVenue: &domain.Event{ID: "party"}},
		upcoming:            []domain.Event{{ID: "late", Title: "After", Latitude: &lat, Longitude: &lng}},
	}
	dance := &bootstrapDanceService{items: []ports.DanceCatchUp{{EventID: "last-week", Steps: 300}}}
	code, body := bootstrap(t, events, dance, "?lat=-34.9&lng=-56.2")
	if code != http.StatusOK {
		t.Fatalf("respondió %d", code)
	}
	if body["userId"] != "user-1" || body["serverTime"] == nil {
		t.Fatalf("falta userId o serverTime: %+v", body)
	}
	live, _ := body["liveStatus"].(map[string]interface{})
	if live["isAtVenue"] != true || live["userSteps"] != float64(120) {
		t.Fatalf("liveStatus = %+v", live)
	}
	upcoming, _ := body["upcoming"].([]interface{})
	if len(upcoming) != 1 || upcoming[0].(map[string]interface{})["id"] != "late" || upcoming[0].(map[string]interface{})["latitude"] != lat {
		t.Fatalf("upcoming = %+v", body["upcoming"])
	}
	if events.within != BootstrapUpcomingWindow {
		t.Fatalf("ventana = %v", events.within)
	}
	catchUp, _ := body["catchUp"].([]interface{})
	if len(catchUp) != 1 || catchUp[0].(map[string]interface{})["eventId"] != "last-week" {
		t.Fatalf("catchUp = %+v", body["catchUp"])
	}
}

func TestBootstrapWithoutLocationUsesTodayEvent(t *testing.T) {
	events := &bootstrapEventService{arrivalEventService: arrivalEventService{today: &domain.Event{ID: "tonight"}}}
	code, body := bootstrap(t, events, &bootstrapDanceService{}, "")
	if code != http.StatusOK {
		t.Fatalf("sin ubicación respondió %d", code)
	}
	live, _ := body["liveStatus"].(map[string]interface{})
	if live["isLive"] != true || live["isAtVenue"] != false {
		t.Fatalf("liveStatus = %+v", live)
	}
}

func TestBootstrapSideListsFailSoft(t *testing.T) {
	events := &bootstrapEventService{upcomingErr: sql.ErrConnDone}
	code, body := bootstrap(t, events, &bootstrapDanceService{err: sql.ErrConnDone}, "")
	if code != http.StatusOK {
		t.Fatalf("respondió %d", code)
	}
	if up, ok := body["upcoming"].([]interface{}); !ok || len(up) != 0 {
		t.Fatalf("upcoming = %#v", body["upcoming"])
	}
	if cu, ok := body["catchUp"].([]interface{}); !ok || len(cu) != 0 {
		t.Fatalf("catchUp = %#v", body["catchUp"])
	}
	if live, _ := body["liveStatus"].(map[string]interface{}); live["isLive"] != false {
		t.Fatalf("liveStatus = %+v", live)
	}
}

func TestBootstrapRejectsBadCoordinates(t *testing.T) {
	if code, _ := bootstrap(t, &bootstrapEventService{}, nil, "?lat=200&lng=0"); code != http.StatusBadRequest {
		t.Fatalf("coordenadas imposibles respondieron %d", code)
	}
}
