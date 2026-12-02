package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"root-backend-service/internal/core/ports"

	"github.com/go-chi/chi/v5"
)

type notMemberDanceService struct {
	ports.DanceService
}

func (notMemberDanceService) AddCrewMembers(context.Context, string, []string, string) (map[string]interface{}, error) {
	return nil, ports.ErrNotCrewMember
}

func (notMemberDanceService) AddCrewEvent(context.Context, string, string, string) error {
	return ports.ErrNotCrewMember
}

func crewPost(target, body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	rc := chi.NewRouteContext()
	rc.URLParams.Add("id", "11111111-1111-1111-1111-111111111111")
	ctx := context.WithValue(req.Context(), chi.RouteCtxKey, rc)
	ctx = context.WithValue(ctx, UserIDKey, "22222222-2222-2222-2222-222222222222")
	return req.WithContext(ctx)
}

func TestAddCrewMembersNonMemberIsForbidden(t *testing.T) {
	h := &DanceHandler{danceService: notMemberDanceService{}}
	rec := httptest.NewRecorder()
	h.AddCrewMembers(rec, crewPost("/v1/crews/x/members", `{"memberIds":["22222222-2222-2222-2222-222222222222"]}`))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "inviteCode") {
		t.Fatalf("response leaks invite code: %s", rec.Body.String())
	}
}

func TestAddCrewEventNonMemberIsForbidden(t *testing.T) {
	h := &DanceHandler{danceService: notMemberDanceService{}}
	rec := httptest.NewRecorder()
	h.AddCrewEvent(rec, crewPost("/v1/crews/x/events", `{"eventId":"33333333-3333-3333-3333-333333333333"}`))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}
