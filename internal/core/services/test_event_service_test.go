package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

type testEventRepoStub struct {
	testers    map[string]bool
	endedAfter time.Time
	created    *domain.NewTestEvent
	deleted    string
}

func (s *testEventRepoStub) IsEventTester(_ context.Context, userID string) (bool, error) {
	return s.testers[userID], nil
}
func (s *testEventRepoStub) EventVisibleTo(context.Context, string, string) (bool, error) {
	return true, nil
}
func (s *testEventRepoStub) ListTestEvents(_ context.Context, _ string, endedAfter time.Time) ([]domain.Event, error) {
	s.endedAfter = endedAfter
	return nil, nil
}
func (s *testEventRepoStub) CreateTestEvent(_ context.Context, _ string, event domain.NewTestEvent) (*domain.Event, error) {
	s.created = &event
	return &domain.Event{ID: "e1", TestOnly: true}, nil
}
func (s *testEventRepoStub) DeleteTestEvent(_ context.Context, eventID string) error {
	s.deleted = eventID
	return nil
}

func floatPtr(v float64) *float64 { return &v }
func intPtr(v int) *int           { return &v }

func TestValidateTestEvent(t *testing.T) {
	// 14/12/2026 18:00 en Montevideo, en forma UTC.
	now := time.Date(2026, 12, 14, 18, 0, 0, 0, time.UTC)
	valid := func() ports.CreateTestEventRequest {
		return ports.CreateTestEventRequest{Title: "Prueba", StartsAt: "2026-12-14T21:00", EndsAt: "2026-12-15T02:00",
			Latitude: floatPtr(-34.9), Longitude: floatPtr(-56.16)}
	}
	cases := []struct {
		name    string
		edit    func(*ports.CreateTestEventRequest)
		wantErr bool
		check   func(*testing.T, domain.NewTestEvent)
	}{
		{name: "válido con valores por defecto", edit: func(*ports.CreateTestEventRequest) {}, check: func(t *testing.T, e domain.NewTestEvent) {
			if !e.StartsAt.Equal(time.Date(2026, 12, 14, 21, 0, 0, 0, time.UTC)) || !e.EndsAt.Equal(time.Date(2026, 12, 15, 2, 0, 0, 0, time.UTC)) {
				t.Fatalf("times %v %v", e.StartsAt, e.EndsAt)
			}
			if e.GeofenceRadiusMeters != 150 || e.Location != "Evento de prueba" || e.Title != "Prueba" {
				t.Fatalf("defaults %+v", e)
			}
		}},
		{name: "en curso (empezó antes)", edit: func(r *ports.CreateTestEventRequest) { r.StartsAt = "2026-12-14T10:00" }},
		{name: "con segundos", edit: func(r *ports.CreateTestEventRequest) { r.EndsAt = "2026-12-15T02:00:15" }, check: func(t *testing.T, e domain.NewTestEvent) {
			if e.EndsAt.Second() != 15 {
				t.Fatalf("seconds lost: %v", e.EndsAt)
			}
		}},
		{name: "radio y lugar propios", edit: func(r *ports.CreateTestEventRequest) {
			r.GeofenceRadiusMeters, r.Location = intPtr(50), strPtr("  Casa  ")
		}, check: func(t *testing.T, e domain.NewTestEvent) {
			if e.GeofenceRadiusMeters != 50 || e.Location != "Casa" {
				t.Fatalf("%+v", e)
			}
		}},
		{name: "lugar vacío usa el de por defecto", edit: func(r *ports.CreateTestEventRequest) { r.Location = strPtr(" ") }, check: func(t *testing.T, e domain.NewTestEvent) {
			if e.Location != domain.TestEventDefaultLocation {
				t.Fatalf("%q", e.Location)
			}
		}},
		{name: "24 h justas", edit: func(r *ports.CreateTestEventRequest) { r.EndsAt = "2026-12-15T21:00" }},
		{name: "título de 80", edit: func(r *ports.CreateTestEventRequest) { r.Title = repeatRune('ñ', 80) }},
		{name: "título de 81", edit: func(r *ports.CreateTestEventRequest) { r.Title = repeatRune('ñ', 81) }, wantErr: true},
		{name: "más de 24 h", edit: func(r *ports.CreateTestEventRequest) { r.EndsAt = "2026-12-15T21:01" }, wantErr: true},
		{name: "fin igual al inicio", edit: func(r *ports.CreateTestEventRequest) { r.EndsAt = r.StartsAt }, wantErr: true},
		{name: "fin ahora mismo", edit: func(r *ports.CreateTestEventRequest) { r.StartsAt, r.EndsAt = "2026-12-14T17:00", "2026-12-14T18:00" }, wantErr: true},
		{name: "formato con zona", edit: func(r *ports.CreateTestEventRequest) { r.StartsAt = "2026-12-14T21:00:00-03:00" }, wantErr: true},
		{name: "sin longitud", edit: func(r *ports.CreateTestEventRequest) { r.Longitude = nil }, wantErr: true},
		{name: "latitud 90 vale", edit: func(r *ports.CreateTestEventRequest) { r.Latitude = floatPtr(90) }},
		{name: "solo latitud 0 vale", edit: func(r *ports.CreateTestEventRequest) { r.Latitude = floatPtr(0) }},
		{name: "(0,0)", edit: func(r *ports.CreateTestEventRequest) { r.Latitude, r.Longitude = floatPtr(0), floatPtr(0) }, wantErr: true},
		{name: "radio 1000 vale", edit: func(r *ports.CreateTestEventRequest) { r.GeofenceRadiusMeters = intPtr(1000) }},
		{name: "radio 0", edit: func(r *ports.CreateTestEventRequest) { r.GeofenceRadiusMeters = intPtr(0) }, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := valid()
			tc.edit(&req)
			event, err := validateTestEvent(req, now)
			var validation *domain.ValidationError
			if tc.wantErr {
				if !errors.As(err, &validation) || validation.Message == "" {
					t.Fatalf("err = %v, want a validation error", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.check != nil {
				tc.check(t, event)
			}
		})
	}
}

func repeatRune(r rune, n int) string {
	out := make([]rune, n)
	for i := range out {
		out[i] = r
	}
	return string(out)
}

func TestTestEventServiceRequiresTester(t *testing.T) {
	repo := &testEventRepoStub{testers: map[string]bool{"tester": true}}
	svc := NewTestEventService(repo)
	ctx := context.Background()
	for _, user := range []string{"", "otro"} {
		if _, err := svc.List(ctx, user); !errors.Is(err, domain.ErrNotEventTester) {
			t.Fatalf("List(%q) = %v", user, err)
		}
		if _, err := svc.Create(ctx, user, ports.CreateTestEventRequest{}); !errors.Is(err, domain.ErrNotEventTester) {
			t.Fatalf("Create(%q) = %v", user, err)
		}
		if err := svc.Delete(ctx, user, "e1"); !errors.Is(err, domain.ErrNotEventTester) {
			t.Fatalf("Delete(%q) = %v", user, err)
		}
	}
	if repo.created != nil || repo.deleted != "" {
		t.Fatalf("a non tester changed data")
	}
	if err := svc.Delete(ctx, "tester", " e1 "); err != nil || repo.deleted != "e1" {
		t.Fatalf("Delete = %v (%q)", err, repo.deleted)
	}
}

func TestTestEventListKeepsSevenDaysAfterEnd(t *testing.T) {
	repo := &testEventRepoStub{testers: map[string]bool{"tester": true}}
	svc := &testEventService{repo: repo, now: func() time.Time { return time.Date(2026, 12, 14, 21, 0, 0, 0, time.UTC) }}
	events, err := svc.List(context.Background(), "tester")
	if err != nil || events == nil || len(events) != 0 {
		t.Fatalf("List = %v, %v", events, err)
	}
	// 21:00 UTC es 18:00 en Montevideo: el corte es una semana antes, en hora local.
	if want := time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC); !repo.endedAfter.Equal(want) {
		t.Fatalf("endedAfter = %v, want %v", repo.endedAfter, want)
	}
}
