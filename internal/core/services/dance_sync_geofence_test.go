package services

import (
	"context"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// geofenceOnlyEventRepo implementa ports.EventGeofenceReader y falla si se usa el detalle completo.
type geofenceOnlyEventRepo struct {
	fakeEventRepoForDance
	geofenceCalls int
	detailCalls   int
}

func (f *geofenceOnlyEventRepo) GetEventGeofence(ctx context.Context, eventID string) (*domain.Event, error) {
	f.geofenceCalls++
	return f.fakeEventRepoForDance.GetEventByID(ctx, eventID, "")
}

func (f *geofenceOnlyEventRepo) GetEventByID(ctx context.Context, id string, currentUserID string) (*domain.Event, error) {
	f.detailCalls++
	return f.fakeEventRepoForDance.GetEventByID(ctx, id, currentUserID)
}

func TestSyncStepsUsesLightweightGeofenceWhenAvailable(t *testing.T) {
	lat, lng, radius := -34.9081457, -56.1842298, 500
	eventID := "7b1a602d-0051-46a4-90f1-216768ef0247"
	repo := &geofenceOnlyEventRepo{fakeEventRepoForDance: fakeEventRepoForDance{events: map[string]*domain.Event{
		eventID: {ID: eventID, Latitude: &lat, Longitude: &lng, GeofenceRadiusMeters: &radius},
	}}}
	var _ ports.EventGeofenceReader = repo
	svc := NewDanceService(&fakeDanceRepo{}, repo)

	request := ports.SyncDanceRequest{EventID: eventID, StepsCount: 10, StartTime: time.Now().Add(-time.Minute), EndTime: time.Now(), Lat: lat + 0.0036, Lng: lng}
	session, err := svc.SyncSteps(context.Background(), "user-1", request)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if !session.IsValidated {
		t.Fatal("expected ~400 m inside a 500 m geofence to be validated")
	}
	if repo.geofenceCalls != 1 || repo.detailCalls != 0 {
		t.Fatalf("expected only the geofence lookup, got geofence=%d detail=%d", repo.geofenceCalls, repo.detailCalls)
	}

	request.EventID = "missing"
	if _, err := svc.SyncSteps(context.Background(), "user-1", request); err == nil {
		t.Fatal("expected an unknown event to be rejected")
	}
}
