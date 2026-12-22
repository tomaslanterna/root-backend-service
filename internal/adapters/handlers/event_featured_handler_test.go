package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"root-backend-service/internal/core/domain"
)

func TestFeaturedShowsEveryEventWithAndWithoutSession(t *testing.T) {
	service := &eventServiceStub{featured: []domain.Event{{ID: "a"}, {ID: "b"}, {ID: "c"}}}
	h := NewEventHandler(service, nil, nil)
	for _, req := range []*http.Request{
		visibilityRequest(http.MethodGet, "/v1/events/featured", "user-1", "", nil),
		httptest.NewRequest(http.MethodGet, "/v1/events/featured", nil),
	} {
		rec := httptest.NewRecorder()
		h.GetFeaturedEvents(rec, req)
		var body struct {
			Data []domain.Event `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK || len(body.Data) != 3 {
			t.Fatalf("%d %s", rec.Code, rec.Body.String())
		}
	}
	rec := httptest.NewRecorder()
	h.GetFeaturedEvents(rec, visibilityRequest(http.MethodGet, "/v1/events/featured", "user-1", "", nil))
	if rec.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal("con sesión la respuesta no se cachea")
	}
}
