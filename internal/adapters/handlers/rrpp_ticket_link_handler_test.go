package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

type ticketLinkServiceStub struct {
	ports.EventRRPPService
	links                       *domain.RRPPTicketLinks
	all                         *domain.RRPPAllTicketLinks
	err                         error
	viewer, event, rrpp, rawURL string
	cleared                     bool
}

func (s *ticketLinkServiceStub) MyTicketLinks(_ context.Context, viewer string) (*domain.RRPPTicketLinks, error) {
	s.viewer = viewer
	return s.links, s.err
}
func (s *ticketLinkServiceStub) AllTicketLinks(_ context.Context, viewer string) (*domain.RRPPAllTicketLinks, error) {
	s.viewer = viewer
	return s.all, s.err
}
func (s *ticketLinkServiceStub) SetTicketURL(_ context.Context, viewer, event, rrpp, raw string) (*domain.RRPPTicketLink, error) {
	s.viewer, s.event, s.rrpp, s.rawURL = viewer, event, rrpp, raw
	if s.err != nil {
		return nil, s.err
	}
	return &domain.RRPPTicketLink{EventID: event, UserID: rrpp, TicketURL: raw}, nil
}
func (s *ticketLinkServiceStub) ClearTicketURL(_ context.Context, viewer, event, rrpp string) error {
	s.viewer, s.event, s.rrpp, s.cleared = viewer, event, rrpp, true
	return s.err
}

func ticketLinkRequest(method, body, viewer, eventID, userID string) *http.Request {
	req := httptest.NewRequest(method, "/", strings.NewReader(body))
	if viewer != "" {
		req = req.WithContext(context.WithValue(req.Context(), UserIDKey, viewer))
	}
	routeCtx := chi.NewRouteContext()
	routeCtx.URLParams.Add("id", eventID)
	routeCtx.URLParams.Add("userId", userID)
	return req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx))
}

func TestRRPPTicketLinkPutResolvesMe(t *testing.T) {
	svc := &ticketLinkServiceStub{}
	rec := httptest.NewRecorder()
	NewRRPPTicketLinkHandler(svc, nil).SetTicketURL(rec, ticketLinkRequest(http.MethodPut, `{"ticketUrl":"https://t.com/x"}`, "u1", "e1", "me"))
	if rec.Code != http.StatusOK || svc.viewer != "u1" || svc.rrpp != "u1" || svc.event != "e1" || svc.rawURL != "https://t.com/x" {
		t.Fatalf("status %d stub %+v body %s", rec.Code, svc, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), `"ticketUrl":"https://t.com/x"`) {
		t.Fatalf("body %s", rec.Body)
	}
}

func TestRRPPTicketLinkErrors(t *testing.T) {
	cases := []struct {
		err  error
		code int
		api  string
	}{
		{&domain.ValidationError{Message: "El link tiene que empezar con https://"}, http.StatusBadRequest, "invalid_ticket_url"},
		{domain.ErrInvalidID, http.StatusBadRequest, "invalid_id"},
		{domain.ErrRRPPTicketLinkForbidden, http.StatusForbidden, "forbidden"},
		{domain.ErrRRPPNotAssigned, http.StatusNotFound, "rrpp_not_assigned"},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		NewRRPPTicketLinkHandler(&ticketLinkServiceStub{err: tc.err}, nil).
			SetTicketURL(rec, ticketLinkRequest(http.MethodPut, `{"ticketUrl":"x"}`, "u1", "e1", "u2"))
		if rec.Code != tc.code || !strings.Contains(rec.Body.String(), `"code":"`+tc.api+`"`) {
			t.Errorf("%v: status %d body %s", tc.err, rec.Code, rec.Body)
		}
	}
	rec := httptest.NewRecorder()
	NewRRPPTicketLinkHandler(&ticketLinkServiceStub{}, nil).SetTicketURL(rec, ticketLinkRequest(http.MethodPut, `nope`, "u1", "e1", "me"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad body: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	NewRRPPTicketLinkHandler(&ticketLinkServiceStub{}, nil).SetTicketURL(rec, ticketLinkRequest(http.MethodPut, `{}`, "", "e1", "me"))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no session: %d", rec.Code)
	}
}

func TestRRPPTicketLinkDelete(t *testing.T) {
	svc := &ticketLinkServiceStub{}
	rec := httptest.NewRecorder()
	NewRRPPTicketLinkHandler(svc, nil).ClearTicketURL(rec, ticketLinkRequest(http.MethodDelete, "", "admin", "e1", "u2"))
	if rec.Code != http.StatusNoContent || !svc.cleared || svc.rrpp != "u2" || svc.viewer != "admin" {
		t.Fatalf("status %d stub %+v", rec.Code, svc)
	}
}

func TestMyTicketLinksSignsFlyersAndShape(t *testing.T) {
	ticket := "https://t.com/general"
	svc := &ticketLinkServiceStub{links: &domain.RRPPTicketLinks{Events: []domain.RRPPAssignedEvent{
		{EventID: "e1", Title: "Fiesta", Slug: "fiesta", Date: time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC), FlyerURL: "events/e1.jpg", EventTicketURL: &ticket},
		{EventID: "e2", Title: "Otra", FlyerURL: "https://cdn.test/ya-firmada.jpg"},
	}}}
	rec := httptest.NewRecorder()
	NewRRPPTicketLinkHandler(svc, &avatarStorage{url: "https://cdn.test/"}).MyTicketLinks(rec, ticketLinkRequest(http.MethodGet, "", "u1", "", ""))
	if rec.Code != http.StatusOK || svc.viewer != "u1" || rec.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("status %d headers %v", rec.Code, rec.Header())
	}
	var body struct {
		Events []map[string]any `json:"events"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Events) != 2 {
		t.Fatalf("body %s (%v)", rec.Body, err)
	}
	if body.Events[0]["flyerUrl"] != "https://cdn.test/events/e1.jpg" || body.Events[1]["flyerUrl"] != "https://cdn.test/ya-firmada.jpg" {
		t.Fatalf("flyers %v", body.Events)
	}
	if body.Events[0]["eventTicketUrl"] != ticket || body.Events[0]["slug"] != "fiesta" {
		t.Fatalf("shape %v", body.Events[0])
	}
	if _, ok := body.Events[0]["ticketUrl"]; ok {
		t.Fatalf("without an own link, ticketUrl is omitted: %v", body.Events[0])
	}
}

func TestAllTicketLinksForAdminsSignsFlyersAndAvatars(t *testing.T) {
	avatar, signed := "avatars/u1.jpg", "https://cdn.test/a.jpg"
	svc := &ticketLinkServiceStub{all: &domain.RRPPAllTicketLinks{Events: []domain.RRPPEventTicketLinks{{
		RRPPAssignedEvent: domain.RRPPAssignedEvent{EventID: "e1", Title: "Fiesta", FlyerURL: "events/e1.jpg"},
		RRPPs: []domain.RRPPTicketLinkRRPP{
			{UserID: "u1", Name: "Vale", Username: "vale", AvatarURL: &avatar, TicketURL: strPtr("https://t.com/vale")},
			{UserID: "u2", Name: "Bruno", Username: "bruno", AvatarURL: &signed},
		},
	}}}}
	rec := httptest.NewRecorder()
	NewRRPPTicketLinkHandler(svc, &avatarStorage{url: "https://cdn.test/"}).AllTicketLinks(rec, ticketLinkRequest(http.MethodGet, "", "admin", "", ""))
	if rec.Code != http.StatusOK || svc.viewer != "admin" {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
	var body struct {
		Events []struct {
			EventID  string           `json:"eventId"`
			FlyerURL string           `json:"flyerUrl"`
			RRPPs    []map[string]any `json:"rrpps"`
		} `json:"events"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Events) != 1 || len(body.Events[0].RRPPs) != 2 {
		t.Fatalf("body %s (%v)", rec.Body, err)
	}
	ev := body.Events[0]
	if ev.FlyerURL != "https://cdn.test/events/e1.jpg" || ev.RRPPs[0]["avatarUrl"] != "https://cdn.test/avatars/u1.jpg" ||
		ev.RRPPs[1]["avatarUrl"] != signed || ev.RRPPs[0]["ticketUrl"] != "https://t.com/vale" {
		t.Fatalf("event %+v", ev)
	}
	if _, ok := ev.RRPPs[1]["ticketUrl"]; ok {
		t.Fatalf("without a link, ticketUrl is omitted: %v", ev.RRPPs[1])
	}
}

func TestAllTicketLinksForbiddenForNonAdmins(t *testing.T) {
	rec := httptest.NewRecorder()
	NewRRPPTicketLinkHandler(&ticketLinkServiceStub{err: domain.ErrRRPPTicketLinkForbidden}, nil).
		AllTicketLinks(rec, ticketLinkRequest(http.MethodGet, "", "u1", "", ""))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	NewRRPPTicketLinkHandler(&ticketLinkServiceStub{}, nil).AllTicketLinks(rec, ticketLinkRequest(http.MethodGet, "", "", "", ""))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no session: %d", rec.Code)
	}
}
