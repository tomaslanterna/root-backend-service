package handlers

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
	"root-backend-service/internal/services/survey"
)

type surveyEventFake struct {
	ports.EventService
	event *domain.Event
	err   error
}

func (f surveyEventFake) GetEventByID(context.Context, string, string) (*domain.Event, error) {
	return f.event, f.err
}

// La reseña se abre al terminar la fiesta: 7 h después del inicio (hora de Montevideo) si no tiene hora de fin.
func TestSurveyOpensWhenThePartyEnds(t *testing.T) {
	montevideoWall := func(ago time.Duration) time.Time { return time.Now().UTC().Add(-3 * time.Hour).Add(-ago) }
	for name, tc := range map[string]struct {
		event  *domain.Event
		err    error
		status int
	}{
		"a las 5 h":                 {&domain.Event{Date: montevideoWall(5 * time.Hour)}, nil, 400},
		"a las 6 h 30":              {&domain.Event{Date: montevideoWall(6*time.Hour + 30*time.Minute)}, nil, 400},
		"a las 8 h":                 {&domain.Event{Date: montevideoWall(8 * time.Hour)}, nil, 200},
		"no se pudo leer el evento": {nil, errors.New("db down"), 500},
	} {
		h := NewSurveyHandler(survey.NewSurveyService(&surveyHTTPRepo{}), surveyEventFake{event: tc.event, err: tc.err})
		route := chi.NewRouteContext()
		route.URLParams.Add("id", uuid.NewString())
		r := httptest.NewRequest("POST", "/", strings.NewReader(`{"general_rating":5}`))
		r = r.WithContext(context.WithValue(context.WithValue(r.Context(), chi.RouteCtxKey, route), UserIDKey, uuid.NewString()))
		w := httptest.NewRecorder()
		h.SubmitSurvey(w, r)
		if w.Code != tc.status {
			t.Errorf("%s: %d, se esperaba %d", name, w.Code, tc.status)
		}
	}
}
