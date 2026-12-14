package services

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// Eventos de prueba ocultos (GET/POST/DELETE /v1/test-events). Ver domain/test_event.go.

// testEventZone es la zona de los eventos de prueba (siempre Uruguay). Uruguay no tiene horario de verano desde 2015:
// si el binario no trae la base de zonas horarias, -03:00 fijo da lo mismo.
var testEventZone = func() *time.Location {
	if loc, err := time.LoadLocation("America/Montevideo"); err == nil {
		return loc
	}
	return time.FixedZone("UYT", -3*60*60)
}()

// testEventLayouts: hora local sin zona, con o sin segundos.
var testEventLayouts = []string{"2006-01-02T15:04", "2006-01-02T15:04:05"}

type testEventService struct {
	repo ports.TestEventRepository
	now  func() time.Time
}

func NewTestEventService(repo ports.TestEventRepository) ports.TestEventService {
	return &testEventService{repo: repo, now: time.Now}
}

func (s *testEventService) RequireTester(ctx context.Context, userID string) error {
	if strings.TrimSpace(userID) == "" {
		return domain.ErrNotEventTester
	}
	ok, err := s.repo.IsEventTester(ctx, userID)
	if err != nil {
		return fmt.Errorf("checking event tester: %w", err)
	}
	if !ok {
		return domain.ErrNotEventTester
	}
	return nil
}

func (s *testEventService) List(ctx context.Context, userID string) ([]domain.Event, error) {
	if err := s.RequireTester(ctx, userID); err != nil {
		return nil, err
	}
	endedAfter := montevideoWallClock(s.now()).Add(-domain.TestEventListKeepAfterEnded)
	events, err := s.repo.ListTestEvents(ctx, userID, endedAfter)
	if err != nil {
		return nil, fmt.Errorf("listing test events: %w", err)
	}
	if events == nil {
		events = []domain.Event{}
	}
	return events, nil
}

func (s *testEventService) Create(ctx context.Context, userID string, req ports.CreateTestEventRequest) (*domain.Event, error) {
	if err := s.RequireTester(ctx, userID); err != nil {
		return nil, err
	}
	event, err := validateTestEvent(req, montevideoWallClock(s.now()))
	if err != nil {
		return nil, err
	}
	created, err := s.repo.CreateTestEvent(ctx, userID, event)
	if err != nil {
		return nil, fmt.Errorf("creating test event: %w", err)
	}
	return created, nil
}

func (s *testEventService) Delete(ctx context.Context, userID, eventID string) error {
	if err := s.RequireTester(ctx, userID); err != nil {
		return err
	}
	return s.repo.DeleteTestEvent(ctx, strings.TrimSpace(eventID))
}

// montevideoWallClock pasa un instante a la hora de Montevideo escrita como UTC, la convención de events.date.
func montevideoWallClock(t time.Time) time.Time {
	local := t.In(testEventZone)
	return time.Date(local.Year(), local.Month(), local.Day(), local.Hour(), local.Minute(), local.Second(), 0, time.UTC)
}

// parseTestEventTime lee "2026-12-14T21:00" (o con segundos) como hora de Montevideo en forma UTC.
func parseTestEventTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	for _, layout := range testEventLayouts {
		if t, err := time.Parse(layout, raw); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func invalidTestEvent(message string) error { return &domain.ValidationError{Message: message} }

// validateTestEvent revisa el body de POST /v1/test-events. now es la hora actual de Montevideo en forma UTC.
func validateTestEvent(req ports.CreateTestEventRequest, now time.Time) (domain.NewTestEvent, error) {
	var event domain.NewTestEvent

	event.Title = strings.Join(strings.Fields(req.Title), " ")
	if event.Title == "" {
		return event, invalidTestEvent("Poné un título")
	}
	if utf8.RuneCountInString(event.Title) > domain.TestEventTitleMax {
		return event, invalidTestEvent(fmt.Sprintf("El título puede tener hasta %d caracteres", domain.TestEventTitleMax))
	}

	start, ok := parseTestEventTime(req.StartsAt)
	if !ok {
		return event, invalidTestEvent("startsAt tiene que ser una fecha y hora como 2026-12-14T21:00")
	}
	end, ok := parseTestEventTime(req.EndsAt)
	if !ok {
		return event, invalidTestEvent("endsAt tiene que ser una fecha y hora como 2026-12-15T02:00")
	}
	if !end.After(start) {
		return event, invalidTestEvent("El fin tiene que ser después del inicio")
	}
	if end.Sub(start) > domain.TestEventMaxDuration {
		return event, invalidTestEvent("Un evento de prueba puede durar hasta 24 horas")
	}
	if !end.After(now) {
		return event, invalidTestEvent("El evento ya terminó: elegí un fin en el futuro")
	}
	event.StartsAt, event.EndsAt = start, end

	if req.Latitude == nil || req.Longitude == nil {
		return event, invalidTestEvent("Faltan la latitud y la longitud")
	}
	lat, lng := *req.Latitude, *req.Longitude
	if math.IsNaN(lat) || math.IsInf(lat, 0) || lat < -90 || lat > 90 {
		return event, invalidTestEvent("La latitud tiene que estar entre -90 y 90")
	}
	if math.IsNaN(lng) || math.IsInf(lng, 0) || lng < -180 || lng > 180 {
		return event, invalidTestEvent("La longitud tiene que estar entre -180 y 180")
	}
	if lat == 0 && lng == 0 {
		return event, invalidTestEvent("La ubicación (0, 0) no es válida: revisá el GPS")
	}
	event.Latitude, event.Longitude = lat, lng

	event.GeofenceRadiusMeters = domain.TestEventDefaultRadius
	if req.GeofenceRadiusMeters != nil {
		radius := *req.GeofenceRadiusMeters
		if radius < domain.TestEventMinRadiusMeters || radius > domain.TestEventMaxRadiusMeters {
			return event, invalidTestEvent(fmt.Sprintf("El radio tiene que estar entre %d y %d metros",
				domain.TestEventMinRadiusMeters, domain.TestEventMaxRadiusMeters))
		}
		event.GeofenceRadiusMeters = radius
	}

	event.Location = domain.TestEventDefaultLocation
	if req.Location != nil {
		location := strings.Join(strings.Fields(*req.Location), " ")
		if utf8.RuneCountInString(location) > domain.TestEventLocationMax {
			return event, invalidTestEvent(fmt.Sprintf("El lugar puede tener hasta %d caracteres", domain.TestEventLocationMax))
		}
		if location != "" {
			event.Location = location
		}
	}
	return event, nil
}
