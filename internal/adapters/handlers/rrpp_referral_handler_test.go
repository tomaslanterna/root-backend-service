package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"root-backend-service/internal/core/domain"
)

type rrppServiceStub struct {
	claim   domain.RRPPReferralClaim
	claimed domain.RRPPReferralResult
	panel   *domain.RRPPPanel
	ranking *domain.RRPPRanking
	err     error
}

func (s *rrppServiceStub) Claim(_ context.Context, _ string, claim domain.RRPPReferralClaim) (domain.RRPPReferralResult, error) {
	s.claim = claim
	return s.claimed, s.err
}
func (s *rrppServiceStub) Panel(context.Context, string) (*domain.RRPPPanel, error) { return s.panel, s.err }
func (s *rrppServiceStub) EventRanking(context.Context, string, string) (*domain.RRPPRanking, error) {
	return s.ranking, s.err
}

func rrppRequest(method, path, body, userID, eventID string) *http.Request {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if userID != "" {
		req = req.WithContext(context.WithValue(req.Context(), UserIDKey, userID))
	}
	routeCtx := chi.NewRouteContext()
	routeCtx.URLParams.Add("id", eventID)
	return req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx))
}

func TestRRPPClaimPassesAliasAndEvent(t *testing.T) {
	svc := &rrppServiceStub{claimed: domain.RRPPReferralResult{Event: true}}
	rec := httptest.NewRecorder()
	NewRRPPReferralHandler(svc, nil).Claim(rec, rrppRequest(http.MethodPost, "/v1/rrpp/referrals", `{"rp":"promo","eventId":"fiesta"}`, "u1", ""))
	if rec.Code != http.StatusOK || svc.claim.Alias != "promo" || svc.claim.EventID != "fiesta" {
		t.Fatalf("status %d claim %+v body %s", rec.Code, svc.claim, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), `"event":true`) {
		t.Fatalf("body %s", rec.Body)
	}
}

func TestRRPPClaimNeedsSessionAndValidBody(t *testing.T) {
	h := NewRRPPReferralHandler(&rrppServiceStub{}, nil)
	rec := httptest.NewRecorder()
	h.Claim(rec, rrppRequest(http.MethodPost, "/", `{"rp":"promo"}`, "", ""))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no session: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.Claim(rec, rrppRequest(http.MethodPost, "/", `nope`, "u1", ""))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad body: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	NewRRPPReferralHandler(&rrppServiceStub{err: &domain.ValidationError{Message: "rp inválido"}}, nil).
		Claim(rec, rrppRequest(http.MethodPost, "/", `{"rp":"a b"}`, "u1", ""))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid alias: %d", rec.Code)
	}
}

func TestRRPPPanelForbiddenForRegularUsers(t *testing.T) {
	rec := httptest.NewRecorder()
	NewRRPPReferralHandler(&rrppServiceStub{err: domain.ErrRRPPPanelForbidden}, nil).Panel(rec, rrppRequest(http.MethodGet, "/v1/rrpp/me", "", "u1", ""))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status %d", rec.Code)
	}
}

func TestRRPPRankingErrors(t *testing.T) {
	for err, want := range map[error]int{domain.ErrRRPPRankingForbidden: http.StatusForbidden, domain.ErrEventNotFound: http.StatusNotFound} {
		rec := httptest.NewRecorder()
		NewRRPPReferralHandler(&rrppServiceStub{err: err}, nil).EventRanking(rec, rrppRequest(http.MethodGet, "/", "", "u1", "e"))
		if rec.Code != want {
			t.Fatalf("%v: status %d, want %d", err, rec.Code, want)
		}
	}
}

func TestRRPPRankingSignsAvatarsWithoutTouchingTheCachedRanking(t *testing.T) {
	key := "avatars/promo.jpg"
	cached := &domain.RRPPRanking{EventID: "e", RRPPs: []domain.RRPPRankingEntry{{UserID: "p", AvatarURL: &key}}}
	rec := httptest.NewRecorder()
	NewRRPPReferralHandler(&rrppServiceStub{ranking: cached}, &bannerS3Stub{}).EventRanking(rec, rrppRequest(http.MethodGet, "/", "", "u1", "e"))
	var out domain.RRPPRanking
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || out.RRPPs[0].AvatarURL == nil || *out.RRPPs[0].AvatarURL != "https://signed/"+key {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
	if *cached.RRPPs[0].AvatarURL != key {
		t.Fatalf("cached ranking was modified: %s", *cached.RRPPs[0].AvatarURL)
	}
}
