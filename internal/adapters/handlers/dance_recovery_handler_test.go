package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"root-backend-service/internal/core/ports"
)

// La puesta al día después de la fiesta manda un TOTAL y el sync en vivo, DELTAS: si se pisaran, un delta atrasado
// quedaría sumado encima del total. Antes de que cierre el sync en vivo la respuesta es 425 (la app reintenta más
// tarde), no 409: las apps toman el 409 como "ya no corresponde" y no vuelven a intentar.

type catchUpDanceService struct {
	ports.DanceService
	steps int
	err   error
}

func (s *catchUpDanceService) CatchUpSteps(context.Context, string, ports.DanceCatchUpRequest) (int, error) {
	return s.steps, s.err
}

func postCatchUp(t *testing.T, svc ports.DanceService) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	(&DanceHandler{danceService: svc}).CatchUpSteps(rec, visibilityRequest(http.MethodPost, "/v1/dance/catch-up", "user-1", `{"eventId":"e1","totalSteps":5000}`, nil))
	return rec
}

func TestCatchUpBeforeTheLiveSyncClosesIsTooEarly(t *testing.T) {
	rec := postCatchUp(t, &catchUpDanceService{err: ports.ErrDanceCatchUpTooEarly})
	if rec.Code != http.StatusTooEarly {
		t.Fatalf("puesta al día antes de tiempo respondió %d, want 425", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatal("falta Retry-After: la app tiene que saber que reintenta más tarde")
	}
}

func TestCatchUpWithoutAttendanceIsConflict(t *testing.T) {
	if rec := postCatchUp(t, &catchUpDanceService{err: ports.ErrDanceCatchUpNotAllowed}); rec.Code != http.StatusConflict {
		t.Fatalf("sin asistencia respondió %d, want 409", rec.Code)
	}
}

func TestCatchUpSavedReturnsSteps(t *testing.T) {
	rec := postCatchUp(t, &catchUpDanceService{steps: 5000})
	if rec.Code != http.StatusOK {
		t.Fatalf("puesta al día respondió %d", rec.Code)
	}
	if body := decodeBody(t, rec); body["steps"] != float64(5000) {
		t.Fatalf("steps = %v, want 5000", body["steps"])
	}
}

func TestCatchUpOpensWhenTheLiveSyncCloses(t *testing.T) {
	// Si alguien sube el margen del sync en vivo, la puesta al día tiene que moverse con él (y el front, que espera
	// esto + 5 min: CATCH_UP_DELAY_MS en src/lib/nativeLiveStatus.ts).
	if ports.DanceCatchUpOpensAfterEnd < ports.DanceSyncGraceAfterEnd {
		t.Fatalf("la puesta al día abre a los %v del fin y el sync en vivo cierra a los %v: se pisan",
			ports.DanceCatchUpOpensAfterEnd, ports.DanceSyncGraceAfterEnd)
	}
}
