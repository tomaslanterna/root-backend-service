package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"root-backend-service/internal/core/domain"
)

const mixedCaseTitle = "Fiesta de Año Nuevo – edición Ñandú"
const upperTitle = "FIESTA DE AÑO NUEVO – EDICIÓN ÑANDÚ"

func TestDecorateEventsUppercasesTitlesEvenWithoutStorage(t *testing.T) {
	events := []domain.Event{{Title: mixedCaseTitle}, {Title: ""}}
	decorateEvents(context.Background(), nil, events)
	if events[0].Title != upperTitle || events[1].Title != "" {
		t.Fatalf("titles: %q %q", events[0].Title, events[1].Title)
	}
	decorateEvent(context.Background(), nil, nil) // no debe romper
}

func TestSearchReturnsEventTitlesInUppercase(t *testing.T) {
	results := searchEvents(t, []domain.Event{{ID: "1", Title: mixedCaseTitle}})
	if got := results[0]["title"]; got != upperTitle {
		t.Fatalf("search title: %v", got)
	}
}

func TestFeaturedSwimlanesReturnEventTitlesInUppercase(t *testing.T) {
	h := NewEventHandler(featuredEventService{}, nil, interestsUserRepo{})
	rec := httptest.NewRecorder()
	h.GetFeaturedEvents(rec, httptest.NewRequest(http.MethodGet, "/v1/events/featured", nil))
	var body struct {
		Data []domain.Event `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Data) != 2 || body.Data[0].Title != "FIESTA DE CUMBIA" || body.Data[1].Title != "NOCHE HOUSE" {
		t.Fatalf("featured titles: %+v", body.Data)
	}
}

type titledEventsStub struct{ eventServiceStub }

func (s *titledEventsStub) GetEvents(context.Context, domain.EventFilter, string) ([]domain.Event, int, error) {
	return []domain.Event{{ID: "1", Title: mixedCaseTitle}}, 1, nil
}

func TestEventGridReturnsEventTitlesInUppercase(t *testing.T) {
	h := NewEventHandler(&titledEventsStub{}, nil, nil)
	rec := httptest.NewRecorder()
	h.GetEvents(rec, httptest.NewRequest(http.MethodGet, "/v1/events", nil))
	var body struct {
		Data []domain.Event `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Data) != 1 || body.Data[0].Title != upperTitle {
		t.Fatalf("grid: %s", rec.Body.String())
	}
}
