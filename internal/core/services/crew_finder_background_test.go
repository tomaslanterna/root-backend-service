package services

import (
	"context"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

func TestCrewFinderBackgroundInactiveWaitsLong(t *testing.T) {
	now := time.Date(2026, 12, 18, 3, 0, 0, 0, time.UTC)
	repo := &crewFinderRepoFake{}
	svc := newFinderService(repo, nil, now)

	state, err := svc.Background(context.Background(), finderMe, ports.CrewFinderBackgroundRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if state.Active || state.Until != nil || len(state.Peers) != 0 {
		t.Fatalf("expected inactive state, got %+v", state)
	}
	if state.NextPollMs != domain.CrewFinderBackgroundIdlePoll.Milliseconds() {
		t.Fatalf("expected idle poll, got %d", state.NextPollMs)
	}
	if repo.autoLead != domain.CrewFinderPartyLead || repo.autoTail != domain.CrewFinderPartyTail {
		t.Fatalf("expected party window, got %v/%v", repo.autoLead, repo.autoTail)
	}
}

func TestCrewFinderBackgroundSearchedFirstAndFast(t *testing.T) {
	now := time.Date(2026, 12, 18, 3, 0, 0, 0, time.UTC)
	until := now.Add(4 * time.Hour)
	peers := []domain.CrewFinderBackgroundPeer{{UserID: finderOther}, {UserID: "55555555-5555-5555-5555-555555555555", Live: true}, {UserID: finderPeer, SearchingYou: true}}
	for i := 0; i < domain.CrewFinderBackgroundMaxPeers; i++ {
		peers = append(peers, domain.CrewFinderBackgroundPeer{UserID: "66666666-6666-6666-6666-66666666666" + string(rune('0'+i))})
	}
	repo := &crewFinderRepoFake{background: &domain.CrewFinderBackgroundState{Active: true, Until: &until, Peers: peers}}
	svc := newFinderService(repo, nil, now)

	state, err := svc.Background(context.Background(), finderMe, ports.CrewFinderBackgroundRequest{
		UWB: []ports.CrewFinderUWBOffer{{UserID: finderPeer, Token: "dG9rZW4="}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(repo.bgTokens) != 1 || repo.bgTokens[0].ToUserID != finderPeer {
		t.Fatalf("expected the token for the peer, got %+v", repo.bgTokens)
	}
	if len(state.Peers) != domain.CrewFinderBackgroundMaxPeers {
		t.Fatalf("expected %d peers, got %d", domain.CrewFinderBackgroundMaxPeers, len(state.Peers))
	}
	if state.Peers[0].UserID != finderPeer || !state.Peers[1].Live {
		t.Fatalf("expected searcher first and live second, got %+v", state.Peers[:2])
	}
	if state.NextPollMs != domain.CrewFinderBackgroundFastPoll.Milliseconds() {
		t.Fatalf("expected fast poll while searched, got %d", state.NextPollMs)
	}
}

func TestCrewFinderBackgroundRejectsBadTokens(t *testing.T) {
	svc := newFinderService(&crewFinderRepoFake{}, nil, time.Now())
	_, err := svc.Background(context.Background(), finderMe, ports.CrewFinderBackgroundRequest{
		UWB: []ports.CrewFinderUWBOffer{{UserID: finderMe, Token: "dG9rZW4="}},
	})
	if err == nil {
		t.Fatal("expected a validation error for a token to yourself")
	}
}

func TestCrewFinderShareSavesSearching(t *testing.T) {
	repo := &crewFinderRepoFake{}
	svc := newFinderService(repo, nil, time.Now())
	target := " " + finderPeer + " "
	if _, err := svc.Share(context.Background(), finderCrew, finderMe, ports.CrewFinderShareRequest{Searching: &target}); err != nil {
		t.Fatal(err)
	}
	if repo.searching == nil || *repo.searching != finderPeer {
		t.Fatalf("expected searching %s, got %v", finderPeer, repo.searching)
	}
	empty := ""
	if _, err := svc.Share(context.Background(), finderCrew, finderMe, ports.CrewFinderShareRequest{Searching: &empty}); err != nil {
		t.Fatal(err)
	}
	if repo.searching == nil || *repo.searching != "" {
		t.Fatalf("expected searching cleared, got %v", repo.searching)
	}
	repo.searching = nil
	if _, err := svc.Share(context.Background(), finderCrew, finderMe, ports.CrewFinderShareRequest{}); err != nil {
		t.Fatal(err)
	}
	if repo.searching != nil {
		t.Fatal("an older app without the field must not touch searching")
	}
	self := finderMe
	if _, err := svc.Share(context.Background(), finderCrew, finderMe, ports.CrewFinderShareRequest{Searching: &self}); err == nil {
		t.Fatal("expected an error searching yourself")
	}
}
