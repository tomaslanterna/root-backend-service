package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

const (
	finderCrew  = "11111111-1111-1111-1111-111111111111"
	finderMe    = "22222222-2222-2222-2222-222222222222"
	finderPeer  = "33333333-3333-3333-3333-333333333333"
	finderOther = "44444444-4444-4444-4444-444444444444"
)

type crewFinderRepoFake struct {
	global        bool
	members       []domain.CrewFinderMember
	viewerSharing bool
	notMember     bool
	shared        *domain.CrewFinderFix
	sharedCalls   int
	tokens        []domain.CrewFinderToken
	stopped       bool
	pingErr       error
	locatedAfter  time.Time
	tokenAfter    time.Time
	autoShare     bool
	autoFix       *domain.CrewFinderFix
	autoLead      time.Duration
	autoTail      time.Duration
	searching     *string
	background    *domain.CrewFinderBackgroundState
	bgTokens      []domain.CrewFinderToken
	bgFix         *domain.CrewFinderFix
	bgCalls       int
	nearbyPeers   []string
	nearbyLimit   int
	nearbyCalls   int
}

func (f *crewFinderRepoFake) NearbyPeers(_ context.Context, _ string, limit int) ([]string, error) {
	f.nearbyCalls++
	f.nearbyLimit = limit
	return append([]string(nil), f.nearbyPeers...), nil
}

func (f *crewFinderRepoFake) SetSearching(_ context.Context, _, _ string, targetID string) error {
	f.searching = &targetID
	return nil
}

func (f *crewFinderRepoFake) BackgroundShare(_ context.Context, _ string, fix *domain.CrewFinderFix, tokens []domain.CrewFinderToken, lead, tail time.Duration) (*domain.CrewFinderBackgroundState, error) {
	f.bgCalls++
	f.bgFix, f.bgTokens, f.autoLead, f.autoTail = fix, tokens, lead, tail
	if f.background == nil {
		return &domain.CrewFinderBackgroundState{}, nil
	}
	copyState := *f.background
	copyState.Peers = append([]domain.CrewFinderBackgroundPeer(nil), f.background.Peers...)
	return &copyState, nil
}

func (f *crewFinderRepoFake) FinderMembers(_ context.Context, _, _ string, locatedAfter, tokenAfter time.Time) ([]domain.CrewFinderMember, domain.CrewFinderViewer, error) {
	if f.notMember {
		return nil, domain.CrewFinderViewer{}, domain.ErrCrewFinderNotMember
	}
	f.locatedAfter, f.tokenAfter = locatedAfter, tokenAfter
	out := make([]domain.CrewFinderMember, len(f.members))
	copy(out, f.members)
	return out, domain.CrewFinderViewer{Sharing: f.viewerSharing, AutoShare: f.autoShare}, nil
}

func (f *crewFinderRepoFake) GlobalAutoShare(_ context.Context, _ string) (bool, error) {
	return f.global, nil
}

func (f *crewFinderRepoFake) SetGlobalAutoShare(_ context.Context, _ string, enabled bool) error {
	f.global = enabled
	return nil
}

func (f *crewFinderRepoFake) SetAutoShare(_ context.Context, _, _ string, enabled bool) error {
	if f.notMember {
		return domain.ErrCrewFinderNotMember
	}
	f.autoShare = enabled
	return nil
}

func (f *crewFinderRepoFake) AutoShareFix(_ context.Context, _ string, fix domain.CrewFinderFix, lead, tail time.Duration) (int, error) {
	f.autoFix, f.autoLead, f.autoTail = &fix, lead, tail
	return 2, nil
}

func (f *crewFinderRepoFake) ShareFinder(_ context.Context, _, _ string, fix *domain.CrewFinderFix, tokens []domain.CrewFinderToken) error {
	if f.notMember {
		return domain.ErrCrewFinderNotMember
	}
	f.sharedCalls++
	f.shared = fix
	f.tokens = tokens
	f.viewerSharing = true
	return nil
}

func (f *crewFinderRepoFake) StopFinder(context.Context, string, string) error {
	f.stopped = true
	return nil
}

func (f *crewFinderRepoFake) PingTarget(context.Context, string, string, string) (string, error) {
	if f.pingErr != nil {
		return "", f.pingErr
	}
	return "Mathi", nil
}

type finderNotificationsFake struct {
	ports.NotificationPublisher
	published []domain.NotificationInput
}

func (f *finderNotificationsFake) Publish(_ context.Context, input domain.NotificationInput) error {
	f.published = append(f.published, input)
	return nil
}

func newFinderService(repo *crewFinderRepoFake, notes *finderNotificationsFake, now time.Time) *crewFinderService {
	return &crewFinderService{repo: repo, notifications: notes, nearbySecret: []byte("test-secret"), now: func() time.Time { return now }}
}

func finderPtr[T any](v T) *T { return &v }

func TestCrewFinderStateHidesLocationsUntilYouShare(t *testing.T) {
	now := time.Date(2026, 12, 13, 3, 0, 0, 0, time.UTC)
	seen := now.Add(-20 * time.Second)
	repo := &crewFinderRepoFake{members: []domain.CrewFinderMember{
		{UserID: finderPeer, LastSeenAt: &seen, Location: &domain.CrewFinderLocation{Latitude: -34.9, Longitude: -56.1, Accuracy: 8}, UWBToken: finderPtr("dG9rZW4=")},
		{UserID: finderOther},
	}}
	svc := newFinderService(repo, nil, now)

	state, err := svc.State(context.Background(), finderCrew, finderMe)
	if err != nil {
		t.Fatal(err)
	}
	if state.Sharing {
		t.Fatal("viewer is not sharing")
	}
	peer := state.Members[0]
	if !peer.Sharing || !peer.Live {
		t.Fatalf("peer should be sharing and live: %+v", peer)
	}
	if peer.Location != nil || peer.UWBToken != nil {
		t.Fatalf("locations and tokens must stay hidden until the viewer shares: %+v", peer)
	}
	if state.Members[1].Sharing || state.Members[1].Live {
		t.Fatalf("a member without a row is not sharing: %+v", state.Members[1])
	}
	if got := now.Sub(repo.locatedAfter); got != domain.CrewFinderLocationTTL {
		t.Fatalf("locatedAfter window = %v", got)
	}
	if got := now.Sub(repo.tokenAfter); got != domain.CrewFinderUWBTokenTTL {
		t.Fatalf("tokenAfter window = %v", got)
	}

	repo.viewerSharing = true
	state, err = svc.State(context.Background(), finderCrew, finderMe)
	if err != nil {
		t.Fatal(err)
	}
	if state.Members[0].Location == nil || state.Members[0].UWBToken == nil {
		t.Fatal("sharing viewers see locations and tokens")
	}
}

func TestCrewFinderNearbyKeysFollowSharing(t *testing.T) {
	now := time.Date(2026, 12, 18, 3, 0, 0, 0, time.UTC)
	seen := now.Add(-10 * time.Second)
	repo := &crewFinderRepoFake{members: []domain.CrewFinderMember{{UserID: finderPeer, LastSeenAt: &seen}, {UserID: finderOther}}}
	svc := newFinderService(repo, nil, now)

	state, err := svc.State(context.Background(), finderCrew, finderMe)
	if err != nil {
		t.Fatal(err)
	}
	if state.Nearby != nil || state.Members[0].NearbyKeys != nil {
		t.Fatalf("without sharing there are no Bluetooth keys: %+v", state)
	}

	repo.viewerSharing = true
	state, err = svc.State(context.Background(), finderCrew, finderMe)
	if err != nil {
		t.Fatal(err)
	}
	want := domain.CrewFinderNearbyKeys([]byte("test-secret"), finderMe, now)
	if state.Nearby == nil || len(state.Nearby.Keys) != 2 || state.Nearby.Keys[0] != want[0] {
		t.Fatalf("your own keys for today and tomorrow: %+v", state.Nearby)
	}
	peerKeys := domain.CrewFinderNearbyKeys([]byte("test-secret"), finderPeer, now)
	if got := state.Members[0].NearbyKeys; len(got) != 2 || got[0] != peerKeys[0] {
		t.Fatalf("a sharing member's keys: %+v", got)
	}
	if state.Members[1].NearbyKeys != nil {
		t.Fatal("someone who is not sharing has no keys")
	}

	svc.nearbySecret = nil
	state, err = svc.State(context.Background(), finderCrew, finderMe)
	if err != nil {
		t.Fatal(err)
	}
	if state.Nearby != nil || state.Members[0].NearbyKeys != nil {
		t.Fatal("without a secret the app only uses the backend")
	}
}

func TestCrewFinderLiveWindow(t *testing.T) {
	now := time.Date(2026, 12, 13, 3, 0, 0, 0, time.UTC)
	old := now.Add(-5 * time.Minute)
	repo := &crewFinderRepoFake{viewerSharing: true, members: []domain.CrewFinderMember{{UserID: finderPeer, LastSeenAt: &old}}}
	state, err := newFinderService(repo, nil, now).State(context.Background(), finderCrew, finderMe)
	if err != nil {
		t.Fatal(err)
	}
	if !state.Members[0].Sharing || state.Members[0].Live {
		t.Fatalf("closed the screen 5 min ago: sharing but not live: %+v", state.Members[0])
	}

	// Una ubicación recién mandada con el teléfono bloqueado: comparte, pero no tiene la pantalla abierta.
	recent := now.Add(-10 * time.Second)
	repo.members = []domain.CrewFinderMember{{UserID: finderPeer, LastSeenAt: &recent, SeenInBackground: true, Reachable: true}}
	state, err = newFinderService(repo, nil, now).State(context.Background(), finderCrew, finderMe)
	if err != nil {
		t.Fatal(err)
	}
	if m := state.Members[0]; !m.Sharing || m.Live || !m.Reachable {
		t.Fatalf("locked phone: sharing and reachable, not live: %+v", m)
	}
}

func TestCrewFinderShareValidation(t *testing.T) {
	now := time.Date(2026, 12, 13, 3, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		req     ports.CrewFinderShareRequest
		wantErr bool
		wantFix bool
	}{
		{name: "solo tokens", req: ports.CrewFinderShareRequest{}, wantFix: false},
		{name: "ubicación buena", req: ports.CrewFinderShareRequest{Latitude: finderPtr(-34.9), Longitude: finderPtr(-56.16), Accuracy: finderPtr(6.0)}, wantFix: true},
		{name: "imprecisa se ignora", req: ports.CrewFinderShareRequest{Latitude: finderPtr(-34.9), Longitude: finderPtr(-56.16), Accuracy: finderPtr(900.0)}, wantFix: false},
		{name: "incompleta", req: ports.CrewFinderShareRequest{Latitude: finderPtr(-34.9)}, wantErr: true},
		{name: "fuera de rango", req: ports.CrewFinderShareRequest{Latitude: finderPtr(-134.9), Longitude: finderPtr(-56.16), Accuracy: finderPtr(6.0)}, wantErr: true},
		{name: "cero cero", req: ports.CrewFinderShareRequest{Latitude: finderPtr(0.0), Longitude: finderPtr(0.0), Accuracy: finderPtr(6.0)}, wantErr: true},
		{name: "lectura vieja", req: ports.CrewFinderShareRequest{Latitude: finderPtr(-34.9), Longitude: finderPtr(-56.16), Accuracy: finderPtr(6.0), ObservedAt: finderPtr(now.Add(-time.Hour))}, wantErr: true},
		{name: "lectura del futuro", req: ports.CrewFinderShareRequest{Latitude: finderPtr(-34.9), Longitude: finderPtr(-56.16), Accuracy: finderPtr(6.0), ObservedAt: finderPtr(now.Add(time.Hour))}, wantErr: true},
		{name: "token no base64", req: ports.CrewFinderShareRequest{UWB: []ports.CrewFinderUWBOffer{{UserID: finderPeer, Token: "no es base64!"}}}, wantErr: true},
		{name: "token para mí", req: ports.CrewFinderShareRequest{UWB: []ports.CrewFinderUWBOffer{{UserID: finderMe, Token: "dG9rZW4="}}}, wantErr: true},
		{name: "token sin id", req: ports.CrewFinderShareRequest{UWB: []ports.CrewFinderUWBOffer{{UserID: "x", Token: "dG9rZW4="}}}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &crewFinderRepoFake{}
			_, err := newFinderService(repo, nil, now).Share(context.Background(), finderCrew, finderMe, tc.req)
			var validation *domain.ValidationError
			if tc.wantErr {
				if !errors.As(err, &validation) {
					t.Fatalf("want validation error, got %v", err)
				}
				if repo.sharedCalls != 0 {
					t.Fatal("invalid requests must not be saved")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if (repo.shared != nil) != tc.wantFix {
				t.Fatalf("fix saved = %v, want %v", repo.shared != nil, tc.wantFix)
			}
		})
	}
}

func TestCrewFinderShareDedupesTokens(t *testing.T) {
	now := time.Date(2026, 12, 13, 3, 0, 0, 0, time.UTC)
	repo := &crewFinderRepoFake{}
	state, err := newFinderService(repo, nil, now).Share(context.Background(), finderCrew, finderMe, ports.CrewFinderShareRequest{
		UWB: []ports.CrewFinderUWBOffer{{UserID: finderPeer, Token: "dG9rZW4="}, {UserID: finderPeer, Token: "b3Rybw=="}, {UserID: finderOther, Token: "dG9rZW4="}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(repo.tokens) != 2 || repo.tokens[0].Token != "dG9rZW4=" {
		t.Fatalf("tokens = %+v", repo.tokens)
	}
	if !state.Sharing {
		t.Fatal("after sharing the state says so")
	}
}

func TestCrewFinderNotMember(t *testing.T) {
	repo := &crewFinderRepoFake{notMember: true}
	svc := newFinderService(repo, nil, time.Now())
	if _, err := svc.State(context.Background(), finderCrew, finderMe); !errors.Is(err, domain.ErrCrewFinderNotMember) {
		t.Fatalf("state: %v", err)
	}
	if _, err := svc.Share(context.Background(), finderCrew, finderMe, ports.CrewFinderShareRequest{}); !errors.Is(err, domain.ErrCrewFinderNotMember) {
		t.Fatalf("share: %v", err)
	}
	if _, err := svc.State(context.Background(), "no-uuid", finderMe); !errors.Is(err, domain.ErrCrewFinderNotMember) {
		t.Fatalf("bad id: %v", err)
	}
}

func TestCrewFinderPing(t *testing.T) {
	now := time.Date(2026, 12, 13, 3, 0, 0, 0, time.UTC)
	notes := &finderNotificationsFake{}
	repo := &crewFinderRepoFake{}
	svc := newFinderService(repo, notes, now)

	if err := svc.Ping(context.Background(), finderCrew, finderMe, finderPeer); err != nil {
		t.Fatal(err)
	}
	if len(notes.published) != 1 {
		t.Fatalf("published %d", len(notes.published))
	}
	n := notes.published[0]
	if n.UserID != finderPeer || n.Type != "crew.finder_ping" || n.Category != domain.NotificationCrews {
		t.Fatalf("notification = %+v", n)
	}
	if n.Title != "Mathi te está buscando" || n.Data["crew_id"] != finderCrew || n.Data["user_id"] != finderMe {
		t.Fatalf("notification = %+v", n)
	}
	if n.DedupeKey != domain.CrewFinderPingDedupeKey(finderCrew, finderMe, now) {
		t.Fatalf("dedupe = %s", n.DedupeKey)
	}
	if domain.CrewFinderPingDedupeKey(finderCrew, finderMe, now) == domain.CrewFinderPingDedupeKey(finderCrew, finderMe, now.Add(domain.CrewFinderPingWindow)) {
		t.Fatal("a new window allows a new ping")
	}

	if err := svc.Ping(context.Background(), finderCrew, finderMe, finderMe); !errors.Is(err, domain.ErrCrewFinderSelf) {
		t.Fatalf("self ping: %v", err)
	}
	repo.pingErr = domain.ErrCrewFinderPeer
	if err := svc.Ping(context.Background(), finderCrew, finderMe, finderOther); !errors.Is(err, domain.ErrCrewFinderPeer) {
		t.Fatalf("blocked or outside: %v", err)
	}
	if len(notes.published) != 1 {
		t.Fatal("failed pings must not notify")
	}
}

func TestCrewFinderAutoShare(t *testing.T) {
	now := time.Date(2026, 12, 20, 2, 0, 0, 0, time.UTC)
	repo := &crewFinderRepoFake{}
	svc := newFinderService(repo, &finderNotificationsFake{}, now)

	state, err := svc.SetAutoShare(context.Background(), finderCrew, finderMe, true)
	if err != nil || !state.AutoShare {
		t.Fatalf("enable: %+v %v", state, err)
	}
	if _, err := svc.SetAutoShare(context.Background(), "nope", finderMe, true); !errors.Is(err, domain.ErrCrewFinderNotMember) {
		t.Fatalf("invalid crew id: %v", err)
	}

	req := ports.CrewFinderShareRequest{Latitude: finderPtr(-34.9), Longitude: finderPtr(-56.16), Accuracy: finderPtr(12.0), ObservedAt: finderPtr(now.Add(-10 * time.Second))}
	crews, err := svc.AutoShare(context.Background(), finderMe, req)
	if err != nil || crews != 2 {
		t.Fatalf("auto share: %d %v", crews, err)
	}
	if repo.autoFix == nil || repo.autoLead != domain.CrewFinderPartyLead || repo.autoTail != domain.CrewFinderPartyTail {
		t.Fatalf("window not passed: %+v %v %v", repo.autoFix, repo.autoLead, repo.autoTail)
	}

	// Muy imprecisa: no se guarda, pero no es un error.
	repo.autoFix = nil
	imprecise := req
	imprecise.Accuracy = finderPtr(5000.0)
	if crews, err := svc.AutoShare(context.Background(), finderMe, imprecise); err != nil || crews != 0 || repo.autoFix != nil {
		t.Fatalf("imprecise: %d %v %+v", crews, err, repo.autoFix)
	}
	// Sin ubicación o con tokens UWB: 400.
	var validation *domain.ValidationError
	if _, err := svc.AutoShare(context.Background(), finderMe, ports.CrewFinderShareRequest{}); !errors.As(err, &validation) {
		t.Fatalf("missing location: %v", err)
	}
	withUWB := req
	withUWB.UWB = []ports.CrewFinderUWBOffer{{UserID: finderPeer, Token: "dG9r"}}
	if _, err := svc.AutoShare(context.Background(), finderMe, withUWB); !errors.As(err, &validation) {
		t.Fatalf("uwb: %v", err)
	}
}

func TestCrewFinderGlobalAutoShare(t *testing.T) {
	repo := &crewFinderRepoFake{}
	svc := newFinderService(repo, nil, time.Now())
	if _, err := svc.SetGlobalAutoShare(context.Background(), "no-es-uuid", true); err == nil {
		t.Fatal("un id inválido tendría que fallar")
	}
	enabled, err := svc.SetGlobalAutoShare(context.Background(), finderMe, true)
	if err != nil || !enabled || !repo.global {
		t.Fatalf("enable: %v %v", enabled, err)
	}
	got, err := svc.GlobalAutoShare(context.Background(), finderMe)
	if err != nil || !got {
		t.Fatalf("get: %v %v", got, err)
	}
}
