package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
)

const (
	rrppViewer = "aaaaaaaa-0000-0000-0000-000000000001"
	rrppPromo  = "aaaaaaaa-0000-0000-0000-000000000002"
	rrppOther  = "aaaaaaaa-0000-0000-0000-000000000003"
)

type rrppRepoFake struct {
	roles        map[string]string
	aliases      map[string]string
	eventCalls   []string
	signupCalls  int
	signupAfter  time.Time
	signupEvent  string
	panelCalls   int
	rankingCalls int
	ranking      *domain.RRPPRanking
	rankingErr   error
}

func (f *rrppRepoFake) ViewerRole(_ context.Context, userID string) (string, error) {
	return f.roles[userID], nil
}
func (f *rrppRepoFake) FindRRPPByAlias(_ context.Context, alias string) (string, error) {
	return f.aliases[alias], nil
}
func (f *rrppRepoFake) RecordEventReferral(_ context.Context, eventID, _, _ string) (bool, error) {
	f.eventCalls = append(f.eventCalls, eventID)
	return true, nil
}
func (f *rrppRepoFake) RecordSignupReferral(_ context.Context, _, _, eventID string, after time.Time) (bool, error) {
	f.signupCalls++
	f.signupAfter, f.signupEvent = after, eventID
	return true, nil
}
func (f *rrppRepoFake) Panel(_ context.Context, rrppID string, _ int) (*domain.RRPPPanel, error) {
	f.panelCalls++
	return &domain.RRPPPanel{Username: rrppID, Events: []domain.RRPPPanelEvent{}}, nil
}
func (f *rrppRepoFake) EventRanking(_ context.Context, _ string) (*domain.RRPPRanking, error) {
	f.rankingCalls++
	return f.ranking, f.rankingErr
}

func newRRPPTestService(repo *rrppRepoFake, now time.Time) *rrppReferralService {
	s := NewRRPPReferralService(repo).(*rrppReferralService)
	s.now = func() time.Time { return now }
	return s
}

func TestNormalizeRRPPAlias(t *testing.T) {
	for in, want := range map[string]string{"@Promo.Uy": "promo.uy", " juan_r ": "juan_r", "": "", "a b": "", "<script>": ""} {
		if got := NormalizeRRPPAlias(in); got != want {
			t.Errorf("NormalizeRRPPAlias(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestClaimCountsEventAndSignupForRRPP(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	repo := &rrppRepoFake{aliases: map[string]string{"promo": rrppPromo}}
	got, err := newRRPPTestService(repo, now).Claim(context.Background(), rrppViewer, domain.RRPPReferralClaim{Alias: "@Promo", EventID: "fiesta-x"})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Event || !got.Signup || len(repo.eventCalls) != 1 || repo.eventCalls[0] != "fiesta-x" {
		t.Fatalf("result %+v, event calls %v", got, repo.eventCalls)
	}
	if want := now.Add(-domain.RRPPReferralSignupWindow); !repo.signupAfter.Equal(want) || repo.signupEvent != "fiesta-x" {
		t.Fatalf("signup window %v event %q", repo.signupAfter, repo.signupEvent)
	}
}

func TestClaimWithoutEventOnlyTriesSignup(t *testing.T) {
	repo := &rrppRepoFake{aliases: map[string]string{"promo": rrppPromo}}
	got, err := newRRPPTestService(repo, time.Now()).Claim(context.Background(), rrppViewer, domain.RRPPReferralClaim{Alias: "promo"})
	if err != nil || got.Event || !got.Signup || len(repo.eventCalls) != 0 {
		t.Fatalf("result %+v err %v calls %v", got, err, repo.eventCalls)
	}
}

func TestClaimIgnoresUnknownAliasAndSelf(t *testing.T) {
	repo := &rrppRepoFake{aliases: map[string]string{"yo": rrppViewer}}
	svc := newRRPPTestService(repo, time.Now())
	for _, alias := range []string{"nadie", "yo"} {
		got, err := svc.Claim(context.Background(), rrppViewer, domain.RRPPReferralClaim{Alias: alias, EventID: "e"})
		if err != nil || got.Event || got.Signup {
			t.Fatalf("alias %q: result %+v err %v", alias, got, err)
		}
	}
	if len(repo.eventCalls) != 0 || repo.signupCalls != 0 {
		t.Fatalf("recorded something: %v %d", repo.eventCalls, repo.signupCalls)
	}
}

func TestClaimRejectsInvalidAlias(t *testing.T) {
	_, err := newRRPPTestService(&rrppRepoFake{}, time.Now()).Claim(context.Background(), rrppViewer, domain.RRPPReferralClaim{Alias: "a b"})
	var validation *domain.ValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("err = %v, want validation error", err)
	}
}

func TestPanelOnlyForRRPPAndAdminAndIsCached(t *testing.T) {
	now := time.Now()
	repo := &rrppRepoFake{roles: map[string]string{rrppViewer: "USER", rrppPromo: "rrpp", rrppOther: "ADMIN"}}
	svc := newRRPPTestService(repo, now)
	if _, err := svc.Panel(context.Background(), rrppViewer); !errors.Is(err, domain.ErrRRPPPanelForbidden) {
		t.Fatalf("user err = %v", err)
	}
	for i := 0; i < 3; i++ {
		if _, err := svc.Panel(context.Background(), rrppPromo); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.Panel(context.Background(), rrppOther); err != nil {
		t.Fatal(err)
	}
	if repo.panelCalls != 2 {
		t.Fatalf("panel calls = %d, want 2 (one per RRPP, cached)", repo.panelCalls)
	}
	svc.now = func() time.Time { return now.Add(rrppStatsTTL + time.Second) }
	if _, err := svc.Panel(context.Background(), rrppPromo); err != nil || repo.panelCalls != 3 {
		t.Fatalf("after ttl: calls %d err %v", repo.panelCalls, err)
	}
}

func TestEventRankingForAdminAndInvolvedRRPPOnly(t *testing.T) {
	repo := &rrppRepoFake{
		roles:   map[string]string{rrppViewer: "ADMIN", rrppPromo: "RRPP", rrppOther: "RRPP"},
		ranking: &domain.RRPPRanking{EventID: "e", RRPPs: []domain.RRPPRankingEntry{{UserID: rrppPromo}}},
	}
	svc := newRRPPTestService(repo, time.Now())
	if _, err := svc.EventRanking(context.Background(), rrppViewer, "e"); err != nil {
		t.Fatalf("admin: %v", err)
	}
	if _, err := svc.EventRanking(context.Background(), rrppPromo, "E"); err != nil {
		t.Fatalf("involved rrpp: %v", err)
	}
	if _, err := svc.EventRanking(context.Background(), rrppOther, "e"); !errors.Is(err, domain.ErrRRPPRankingForbidden) {
		t.Fatalf("other rrpp err = %v", err)
	}
	if repo.rankingCalls != 1 {
		t.Fatalf("ranking calls = %d, want 1 (cached by event)", repo.rankingCalls)
	}
}

func TestEventRankingRejectsRegularUsersBeforeQuerying(t *testing.T) {
	repo := &rrppRepoFake{roles: map[string]string{rrppViewer: "USER"}}
	if _, err := newRRPPTestService(repo, time.Now()).EventRanking(context.Background(), rrppViewer, "e"); !errors.Is(err, domain.ErrRRPPRankingForbidden) {
		t.Fatalf("err = %v", err)
	}
	if repo.rankingCalls != 0 {
		t.Fatal("queried the ranking for a regular user")
	}
}
