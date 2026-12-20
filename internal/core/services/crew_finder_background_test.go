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

func TestCrewFinderBackgroundLocation(t *testing.T) {
	now := time.Date(2026, 12, 18, 3, 0, 0, 0, time.UTC)
	until := now.Add(4 * time.Hour)
	repo := &crewFinderRepoFake{background: &domain.CrewFinderBackgroundState{Active: true, Until: &until, LocationSaved: true}}
	svc := newFinderService(repo, nil, now)
	lat, lng, accuracy := -34.9, -56.16, 12.0
	observed := now.Add(-20 * time.Second)

	state, err := svc.Background(context.Background(), finderMe, ports.CrewFinderBackgroundRequest{
		Latitude: &lat, Longitude: &lng, Accuracy: &accuracy, ObservedAt: &observed,
	})
	if err != nil {
		t.Fatal(err)
	}
	if repo.bgFix == nil || repo.bgFix.Latitude != lat || !repo.bgFix.ObservedAt.Equal(observed) {
		t.Fatalf("expected the fix to reach the repository, got %+v", repo.bgFix)
	}
	if !state.LocationSaved {
		t.Fatal("expected locationSaved")
	}

	// Una lectura vieja (o imprecisa) no frena el aviso: se ignora y los tokens siguen.
	stale := now.Add(-domain.CrewFinderMaxFixAge - time.Minute)
	state, err = svc.Background(context.Background(), finderMe, ports.CrewFinderBackgroundRequest{
		Latitude: &lat, Longitude: &lng, Accuracy: &accuracy, ObservedAt: &stale,
		UWB: []ports.CrewFinderUWBOffer{{UserID: finderPeer, Token: "dG9rZW4="}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if repo.bgFix != nil || len(repo.bgTokens) != 1 || repo.bgCalls != 2 {
		t.Fatalf("expected the stale fix dropped and the token kept, got fix %+v tokens %+v", repo.bgFix, repo.bgTokens)
	}
	imprecise := 900.0
	if _, err := svc.Background(context.Background(), finderMe, ports.CrewFinderBackgroundRequest{
		Latitude: &lat, Longitude: &lng, Accuracy: &imprecise,
	}); err != nil || repo.bgFix != nil {
		t.Fatalf("expected an imprecise fix ignored, got err %v fix %+v", err, repo.bgFix)
	}

	// Sin fiesta no se dice que se guardó.
	repo.background = &domain.CrewFinderBackgroundState{LocationSaved: true}
	state, err = svc.Background(context.Background(), finderMe, ports.CrewFinderBackgroundRequest{Latitude: &lat, Longitude: &lng, Accuracy: &accuracy})
	if err != nil {
		t.Fatal(err)
	}
	if state.Active || state.LocationSaved {
		t.Fatalf("expected inactive without location saved, got %+v", state)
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

func TestCrewFinderBackgroundNearbyKeysOnlyWhenAsked(t *testing.T) {
	now := time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC)
	until := now.Add(4 * time.Hour)
	repo := &crewFinderRepoFake{
		background:  &domain.CrewFinderBackgroundState{Active: true, Until: &until},
		nearbyPeers: []string{finderPeer, finderOther},
	}
	svc := newFinderService(repo, nil, now)

	state, err := svc.Background(context.Background(), finderMe, ports.CrewFinderBackgroundRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if state.Nearby != nil || repo.nearbyCalls != 0 {
		t.Fatalf("keys only when the app asks for them: %+v (%d calls)", state.Nearby, repo.nearbyCalls)
	}

	state, err = svc.Background(context.Background(), finderMe, ports.CrewFinderBackgroundRequest{Nearby: true})
	if err != nil {
		t.Fatal(err)
	}
	if state.Nearby == nil || repo.nearbyLimit != domain.CrewFinderNearbyMaxPeers {
		t.Fatalf("expected keys with the peer limit, got %+v (limit %d)", state.Nearby, repo.nearbyLimit)
	}
	mine := domain.CrewFinderNearbyKeys([]byte("test-secret"), finderMe, now)
	if len(state.Nearby.Keys) != 2 || state.Nearby.Keys[0] != mine[0] || state.Nearby.Keys[1] != mine[1] {
		t.Fatalf("your keys for today and tomorrow: %+v", state.Nearby.Keys)
	}
	if len(state.Nearby.Peers) != 2 || state.Nearby.Peers[0].UserID != finderPeer {
		t.Fatalf("expected both peers, got %+v", state.Nearby.Peers)
	}
	peerKeys := domain.CrewFinderNearbyKeys([]byte("test-secret"), finderPeer, now)
	if got := state.Nearby.Peers[0].Keys; len(got) != 2 || got[0] != peerKeys[0] {
		t.Fatalf("the peer's keys: %+v", got)
	}

	// Sin secreto no hay Bluetooth directo, y sin fiesta tampoco (ni se consulta).
	svc.nearbySecret = nil
	if state, err = svc.Background(context.Background(), finderMe, ports.CrewFinderBackgroundRequest{Nearby: true}); err != nil || state.Nearby != nil {
		t.Fatalf("without a secret there are no keys: %+v %v", state, err)
	}
	svc.nearbySecret = []byte("test-secret")
	repo.background = nil
	calls := repo.nearbyCalls
	if state, err = svc.Background(context.Background(), finderMe, ports.CrewFinderBackgroundRequest{Nearby: true}); err != nil || state.Nearby != nil || repo.nearbyCalls != calls {
		t.Fatalf("outside a party there are no keys: %+v %v", state, err)
	}
}

func TestCrewFinderNearbyKeysForAutoShareMembers(t *testing.T) {
	now := time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC)
	repo := &crewFinderRepoFake{viewerSharing: true, members: []domain.CrewFinderMember{{UserID: finderPeer, AutoShare: true}, {UserID: finderOther}}}
	svc := newFinderService(repo, nil, now)

	state, err := svc.State(context.Background(), finderCrew, finderMe)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Members[0].NearbyKeys) != 2 {
		t.Fatalf("someone with \"share at parties\" can be recognised by Bluetooth: %+v", state.Members[0])
	}
	if state.Members[1].NearbyKeys != nil {
		t.Fatal("someone who neither shares nor has the switch has no keys")
	}
}
