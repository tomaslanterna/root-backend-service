package handlers

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Eventos por país: GET /v1/events, /featured y /filters con ?country=.

func TestEventEndpointsUseTheRequestedCountryAndDefaultToUruguay(t *testing.T) {
	for query, want := range map[string]string{"": "UY", "?country=": "UY", "?country=UY": "UY", "?country=ar": "AR", "?country=%20AR%20": "AR"} {
		service := &eventServiceStub{}
		h := NewEventHandler(service, nil, nil)
		for path, serve := range map[string]http.HandlerFunc{
			"/v1/events": h.GetEvents, "/v1/events/featured": h.GetFeaturedEvents, "/v1/events/filters": h.GetEventFilters,
		} {
			rec := httptest.NewRecorder()
			serve(rec, httptest.NewRequest(http.MethodGet, path+query, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s%s: %d %s", path, query, rec.Code, rec.Body.String())
			}
		}
		if service.filter.Country != want || service.featuredCountry != want || service.zonesCountry != want {
			t.Fatalf("%q: se esperaba %s, vino list=%q featured=%q zones=%q", query, want, service.filter.Country, service.featuredCountry, service.zonesCountry)
		}
	}
}

func TestEventEndpointsRejectCountriesWithoutEvents(t *testing.T) {
	service := &eventServiceStub{}
	h := NewEventHandler(service, nil, nil)
	for path, serve := range map[string]http.HandlerFunc{
		"/v1/events": h.GetEvents, "/v1/events/featured": h.GetFeaturedEvents, "/v1/events/filters": h.GetEventFilters,
	} {
		for _, country := range []string{"BR", "ARG", "all"} {
			rec := httptest.NewRecorder()
			serve(rec, httptest.NewRequest(http.MethodGet, path+"?country="+country, nil))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s country=%s: se esperaba 400, vino %d", path, country, rec.Code)
			}
		}
	}
	if service.serviceCalls != 0 {
		t.Fatal("con un país inválido no se consulta el servicio")
	}
}

func TestGetEventsForwardsTheExactZone(t *testing.T) {
	service := &eventServiceStub{}
	rec := httptest.NewRecorder()
	NewEventHandler(service, nil, nil).GetEvents(rec,
		httptest.NewRequest(http.MethodGet, "/v1/events?country=AR&zone=C%C3%B3rdoba", nil))
	if rec.Code != http.StatusOK || service.filter.Zone != "Córdoba" || service.filter.Location != "" {
		t.Fatalf("%d %+v", rec.Code, service.filter)
	}
}

// Pasa por el router real: /events/filters no puede caer en /events/{id}.
func TestEventFiltersRouteReturnsCountryAndZones(t *testing.T) {
	service := &eventServiceStub{}
	router := NewRouter(RouterConfig{EventHandler: NewEventHandler(service, nil, nil)})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/events/filters?country=AR", nil))
	want := `{"country":"AR","zones":[{"name":"CABA y GBA","count":102},{"name":"Mar del Plata","count":32}]}`
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != want {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}

	service.zonesErr = errors.New("db down")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/events/filters", nil))
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "db down") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}
