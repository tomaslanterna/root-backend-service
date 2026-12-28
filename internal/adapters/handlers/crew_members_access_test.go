package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"root-backend-service/internal/core/ports"

	"github.com/go-chi/chi/v5"
)

type crewAccessDance struct {
	ports.DanceService
	removeErr        error
	removed, actor   string
	viewErr          error
	visible, touched bool
}

func (s *crewAccessDance) RemoveCrewMember(_ context.Context, _, userID, actorUserID string) error {
	s.removed, s.actor = userID, actorUserID
	return s.removeErr
}
func (s *crewAccessDance) CanViewCrew(context.Context, string, string) (bool, error) {
	return s.visible, s.viewErr
}
func (s *crewAccessDance) GetCrewEvents(context.Context, string) ([]map[string]interface{}, error) {
	s.touched = true
	return nil, nil
}
func (s *crewAccessDance) AddCrewMembers(context.Context, string, []string, string) (map[string]interface{}, error) {
	s.touched = true
	return map[string]interface{}{}, nil
}

func TestRemoveCrewMember(t *testing.T) {
	const me, other = "22222222-2222-2222-2222-222222222222", "33333333-3333-3333-3333-333333333333"
	for _, tc := range []struct {
		name, target, session string
		err                   error
		status                int
		removed               string
	}{
		{"salir", "me", me, nil, http.StatusNoContent, me},
		{"el host saca a otra persona", other, me, nil, http.StatusNoContent, other},
		{"sin ser host", other, me, ports.ErrNotCrewHost, http.StatusForbidden, other},
		{"el host no se va", "me", me, ports.ErrCrewHostCannotLeave, http.StatusConflict, me},
		{"no es integrante", "me", me, ports.ErrNotCrewMember, http.StatusNotFound, me},
		{"error de base", "me", me, errors.New("x"), http.StatusInternalServerError, me},
		{"sin sesión", "me", "", nil, http.StatusUnauthorized, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &crewAccessDance{removeErr: tc.err}
			rec := httptest.NewRecorder()
			(&DanceHandler{danceService: svc}).RemoveCrewMember(rec, visibilityRequest(http.MethodDelete, "/v1/crews/c/members/x", tc.session, "",
				map[string]string{"id": "c", "userId": tc.target}))
			if rec.Code != tc.status || svc.removed != tc.removed || svc.actor != tc.session {
				t.Fatalf("status %d removed %q actor %q", rec.Code, svc.removed, svc.actor)
			}
		})
	}
}

func TestCrewReadsRequireVisibility(t *testing.T) {
	for _, tc := range []struct {
		visible bool
		err     error
		status  int
	}{{true, nil, http.StatusOK}, {false, nil, http.StatusNotFound}, {false, errors.New("x"), http.StatusInternalServerError}} {
		svc := &crewAccessDance{visible: tc.visible, viewErr: tc.err}
		h := &DanceHandler{danceService: svc}
		r := chi.NewRouter()
		r.With(h.RequireVisibleCrew).Get("/crews/{id}/events", h.GetCrewEvents)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/crews/c1/events", nil))
		if rec.Code != tc.status || svc.touched != tc.visible {
			t.Errorf("visible=%v err=%v: status %d, leyó la crew: %v", tc.visible, tc.err, rec.Code, svc.touched)
		}
	}
}

func TestAddCrewMembersIsCapped(t *testing.T) {
	ids := make([]string, maxCrewMembersPerRequest+1)
	for i := range ids {
		ids[i] = fmt.Sprintf("%q", fmt.Sprintf("00000000-0000-0000-0000-%012d", i))
	}
	svc := &crewAccessDance{}
	rec := httptest.NewRecorder()
	(&DanceHandler{danceService: svc}).AddCrewMembers(rec, crewPost("/v1/crews/x/members", `{"memberIds":[`+strings.Join(ids, ",")+`]}`))
	if rec.Code != http.StatusBadRequest || svc.touched {
		t.Fatalf("status %d, llegó al servicio: %v", rec.Code, svc.touched)
	}
}
