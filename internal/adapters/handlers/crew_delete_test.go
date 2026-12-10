package handlers

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"root-backend-service/internal/core/ports"
)

// deleteDanceService: "crew-1" existe y la creó "host-1"; "crew-broken" falla en la base.
type deleteDanceService struct {
	ports.DanceService
	deleted []string
}

func (s *deleteDanceService) DeleteCrew(_ context.Context, squadID, userID string) error {
	switch {
	case squadID == "crew-broken":
		return errors.New("db down")
	case squadID != "crew-1":
		return sql.ErrNoRows
	case userID != "host-1":
		return ports.ErrNotCrewHost
	}
	s.deleted = append(s.deleted, squadID)
	return nil
}

func TestDeleteCrew(t *testing.T) {
	cases := []struct {
		name   string
		crewID string
		userID string
		want   int
	}{
		{"host borra", "crew-1", "host-1", http.StatusNoContent},
		{"integrante no puede", "crew-1", "user-2", http.StatusForbidden},
		{"no existe", "crew-x", "host-1", http.StatusNotFound},
		{"sin sesión", "crew-1", "", http.StatusUnauthorized},
		{"error de base", "crew-broken", "host-1", http.StatusInternalServerError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := &deleteDanceService{}
			rec := httptest.NewRecorder()
			(&DanceHandler{danceService: svc}).DeleteCrew(rec,
				visibilityRequest(http.MethodDelete, "/v1/crews/"+tc.crewID, tc.userID, "", map[string]string{"id": tc.crewID}))
			if rec.Code != tc.want {
				t.Fatalf("status %d, want %d", rec.Code, tc.want)
			}
			if (tc.want == http.StatusNoContent) != (len(svc.deleted) == 1) {
				t.Fatalf("deleted %v", svc.deleted)
			}
		})
	}
}
