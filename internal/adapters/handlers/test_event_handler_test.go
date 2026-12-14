package handlers

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
	coreServices "root-backend-service/internal/core/services"
)

// testEventRepoFake: testers y eventos en memoria. testOnly guarda, por id, si el evento es de prueba.
type testEventRepoFake struct {
	testers  map[string]bool
	testOnly map[string]bool
	created  []domain.NewTestEvent
	creator  string
	deleted  []string
}

func newTestEventRepoFake() *testEventRepoFake {
	return &testEventRepoFake{
		testers:  map[string]bool{"tester-1": true},
		testOnly: map[string]bool{"11111111-1111-1111-1111-111111111111": true, "22222222-2222-2222-2222-222222222222": false},
	}
}

func (f *testEventRepoFake) IsEventTester(_ context.Context, userID string) (bool, error) {
	return f.testers[userID], nil
}

func (f *testEventRepoFake) EventVisibleTo(_ context.Context, eventID, userID string) (bool, error) {
	testOnly, ok := f.testOnly[eventID]
	return !ok || !testOnly || f.testers[userID], nil
}

func (f *testEventRepoFake) ListTestEvents(context.Context, string, time.Time) ([]domain.Event, error) {
	return []domain.Event{{ID: "11111111-1111-1111-1111-111111111111", Title: "Prueba", TestOnly: true}}, nil
}

func (f *testEventRepoFake) CreateTestEvent(_ context.Context, creatorID string, event domain.NewTestEvent) (*domain.Event, error) {
	f.created = append(f.created, event)
	f.creator = creatorID
	end := event.EndsAt
	radius := event.GeofenceRadiusMeters
	return &domain.Event{ID: "33333333-3333-3333-3333-333333333333", Title: event.Title, Date: event.StartsAt, EndDate: &end,
		Latitude: &event.Latitude, Longitude: &event.Longitude, GeofenceRadiusMeters: &radius, Location: event.Location, TestOnly: true}, nil
}

func (f *testEventRepoFake) DeleteTestEvent(_ context.Context, eventID string) error {
	if !f.testOnly[eventID] {
		return domain.ErrEventNotFound
	}
	f.deleted = append(f.deleted, eventID)
	return nil
}

func testEventRouter(repo *testEventRepoFake) http.Handler {
	return NewRouter(RouterConfig{
		TestEventHandler: NewTestEventHandler(coreServices.NewTestEventService(repo)),
		EventVisibility:  repo,
		EventHandler:     NewEventHandler(&eventServiceStub{}, nil, nil),
	})
}

func doTestEventRequest(t *testing.T, router http.Handler, method, path, user, body string) *httptest.ResponseRecorder {
	t.Helper()
	t.Setenv("JWT_SECRET", "afters-test-secret")
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	if user != "" {
		req.Header.Set("Authorization", "Bearer "+testJWT(t, user))
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

const validTestEventBody = `{"title":"Prueba en casa","startsAt":"2099-12-14T21:00","endsAt":"2099-12-15T02:00","latitude":-34.9,"longitude":-56.16}`

func TestTestEventsRequireTester(t *testing.T) {
	cases := []struct {
		name, method, path, user, body string
		status                         int
	}{
		{"listar sin sesión", http.MethodGet, "/v1/test-events", "", "", http.StatusUnauthorized},
		{"listar no tester", http.MethodGet, "/v1/test-events", "user-1", "", http.StatusForbidden},
		{"crear no tester", http.MethodPost, "/v1/test-events", "user-1", validTestEventBody, http.StatusForbidden},
		{"crear no tester con body roto", http.MethodPost, "/v1/test-events", "user-1", `{`, http.StatusForbidden},
		{"borrar no tester", http.MethodDelete, "/v1/test-events/11111111-1111-1111-1111-111111111111", "user-1", "", http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := newTestEventRepoFake()
			rec := doTestEventRequest(t, testEventRouter(repo), tc.method, tc.path, tc.user, tc.body)
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body.String())
			}
			if tc.status == http.StatusForbidden {
				var body APIError
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Code != "forbidden" || body.Status != http.StatusForbidden {
					t.Fatalf("body %s (%v)", rec.Body.String(), err)
				}
			}
			if len(repo.created) != 0 || len(repo.deleted) != 0 {
				t.Fatalf("a non tester changed data: %+v %+v", repo.created, repo.deleted)
			}
		})
	}
}

func TestCreateTestEventValidation(t *testing.T) {
	cases := []struct{ name, body string }{
		{"body roto", `{`},
		{"sin título", `{"title":"  ","startsAt":"2099-12-14T21:00","endsAt":"2099-12-15T02:00","latitude":-34.9,"longitude":-56.16}`},
		{"título largo", `{"title":"` + strings.Repeat("a", 81) + `","startsAt":"2099-12-14T21:00","endsAt":"2099-12-15T02:00","latitude":-34.9,"longitude":-56.16}`},
		{"fecha con zona", `{"title":"x","startsAt":"2099-12-14T21:00:00Z","endsAt":"2099-12-15T02:00","latitude":-34.9,"longitude":-56.16}`},
		{"fin antes del inicio", `{"title":"x","startsAt":"2099-12-14T21:00","endsAt":"2099-12-14T20:00","latitude":-34.9,"longitude":-56.16}`},
		{"más de 24 h", `{"title":"x","startsAt":"2099-12-14T21:00","endsAt":"2099-12-15T21:01","latitude":-34.9,"longitude":-56.16}`},
		{"ya terminó", `{"title":"x","startsAt":"2020-12-14T21:00","endsAt":"2020-12-15T02:00","latitude":-34.9,"longitude":-56.16}`},
		{"sin coordenadas", `{"title":"x","startsAt":"2099-12-14T21:00","endsAt":"2099-12-15T02:00"}`},
		{"latitud fuera de rango", `{"title":"x","startsAt":"2099-12-14T21:00","endsAt":"2099-12-15T02:00","latitude":-91,"longitude":-56.16}`},
		{"longitud fuera de rango", `{"title":"x","startsAt":"2099-12-14T21:00","endsAt":"2099-12-15T02:00","latitude":-34.9,"longitude":181}`},
		{"punto (0,0)", `{"title":"x","startsAt":"2099-12-14T21:00","endsAt":"2099-12-15T02:00","latitude":0,"longitude":0}`},
		{"radio chico", `{"title":"x","startsAt":"2099-12-14T21:00","endsAt":"2099-12-15T02:00","latitude":-34.9,"longitude":-56.16,"geofenceRadiusMeters":49}`},
		{"radio grande", `{"title":"x","startsAt":"2099-12-14T21:00","endsAt":"2099-12-15T02:00","latitude":-34.9,"longitude":-56.16,"geofenceRadiusMeters":1001}`},
		{"lugar largo", `{"title":"x","startsAt":"2099-12-14T21:00","endsAt":"2099-12-15T02:00","latitude":-34.9,"longitude":-56.16,"location":"` + strings.Repeat("b", 121) + `"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := newTestEventRepoFake()
			rec := doTestEventRequest(t, testEventRouter(repo), http.MethodPost, "/v1/test-events", "tester-1", tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status %d, want 400: %s", rec.Code, rec.Body.String())
			}
			var body APIError
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Code != "invalid_request" || body.Message == "" {
				t.Fatalf("body %s (%v)", rec.Body.String(), err)
			}
			if len(repo.created) != 0 {
				t.Fatalf("created an invalid event: %+v", repo.created)
			}
		})
	}
}

func TestCreateTestEventReturns201(t *testing.T) {
	repo := newTestEventRepoFake()
	rec := doTestEventRequest(t, testEventRouter(repo), http.MethodPost, "/v1/test-events", "tester-1",
		`{"title":"  Prueba   en casa ","startsAt":"2099-12-14T21:00","endsAt":"2099-12-15T02:00:30","latitude":-34.9,"longitude":-56.16}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if len(repo.created) != 1 || repo.creator != "tester-1" {
		t.Fatalf("created %+v by %q", repo.created, repo.creator)
	}
	got := repo.created[0]
	wantStart := time.Date(2099, 12, 14, 21, 0, 0, 0, time.UTC)
	wantEnd := time.Date(2099, 12, 15, 2, 0, 30, 0, time.UTC)
	if got.Title != "Prueba en casa" || !got.StartsAt.Equal(wantStart) || !got.EndsAt.Equal(wantEnd) ||
		got.GeofenceRadiusMeters != domain.TestEventDefaultRadius || got.Location != domain.TestEventDefaultLocation {
		t.Fatalf("event %+v", got)
	}
	var event domain.Event
	if err := json.Unmarshal(rec.Body.Bytes(), &event); err != nil || !event.TestOnly || event.ID == "" {
		t.Fatalf("body %s (%v)", rec.Body.String(), err)
	}
	if !strings.Contains(rec.Body.String(), `"testOnly":true`) {
		t.Fatalf("testOnly missing: %s", rec.Body.String())
	}
}

func TestListTestEventsForTester(t *testing.T) {
	rec := doTestEventRequest(t, testEventRouter(newTestEventRepoFake()), http.MethodGet, "/v1/test-events", "tester-1", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Events []domain.Event `json:"events"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Events) != 1 || !body.Events[0].TestOnly {
		t.Fatalf("body %s (%v)", rec.Body.String(), err)
	}
}

func TestDeleteTestEvent(t *testing.T) {
	cases := []struct {
		name, id string
		status   int
	}{
		{"evento de prueba", "11111111-1111-1111-1111-111111111111", http.StatusNoContent},
		{"evento normal", "22222222-2222-2222-2222-222222222222", http.StatusNotFound},
		{"no existe", "44444444-4444-4444-4444-444444444444", http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := newTestEventRepoFake()
			rec := doTestEventRequest(t, testEventRouter(repo), http.MethodDelete, "/v1/test-events/"+tc.id, "tester-1", "")
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body.String())
			}
			if tc.status == http.StatusNotFound && len(repo.deleted) != 0 {
				t.Fatalf("deleted %v", repo.deleted)
			}
		})
	}
}

// Las acciones por id de un evento de prueba responden 404 a quien no es tester.
func TestEventRoutesHideTestEventsFromNonTesters(t *testing.T) {
	cases := []struct {
		name, id, user string
		status         int
	}{
		{"no tester en evento de prueba", "11111111-1111-1111-1111-111111111111", "user-1", http.StatusNotFound},
		{"tester en evento de prueba", "11111111-1111-1111-1111-111111111111", "tester-1", http.StatusOK},
		{"no tester en evento normal", "22222222-2222-2222-2222-222222222222", "user-1", http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doTestEventRequest(t, testEventRouter(newTestEventRepoFake()), http.MethodPost, "/v1/events/"+tc.id+"/rsvp", tc.user, `{"status":"going"}`)
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body.String())
			}
		})
	}
}

// Todas las rutas por id de evento pasan por el filtro, también las de subrouters y la de swipes ({eventId}).
func TestEventSubroutesHideTestEvents(t *testing.T) {
	const hidden = "11111111-1111-1111-1111-111111111111"
	cases := []struct{ method, path, body string }{
		{http.MethodGet, "/v1/events/" + hidden + "/comments", ""},
		{http.MethodPost, "/v1/events/" + hidden + "/comments", `{"content":"hola"}`},
		{http.MethodDelete, "/v1/events/" + hidden + "/rsvp", ""},
		{http.MethodGet, "/v1/events/" + hidden + "/attendees/followed", ""},
		{http.MethodGet, "/v1/events/" + hidden + "/live-ranking", ""},
		{http.MethodGet, "/v1/dance/events/" + hidden + "/ranking", ""},
		{http.MethodPost, "/v1/events/" + hidden + "/swipes", `{"direction":"like"}`},
		{http.MethodPost, "/v1/events/" + hidden + "/surveys", `{}`},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			rec := doTestEventRequest(t, testEventRouter(newTestEventRepoFake()), tc.method, tc.path, "user-1", tc.body)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("status %d, want 404: %s", rec.Code, rec.Body.String())
			}
		})
	}
}
