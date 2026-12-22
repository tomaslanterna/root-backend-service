package event

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// catalogRepo es el repositorio del catálogo: cuenta las consultas, registra con qué usuario se pidió la parte
// compartida y guarda las respuestas (RSVP) de cada persona.
type catalogRepo struct {
	ports.EventRepository

	listCalls     atomic.Int32
	featuredCalls atomic.Int32
	rsvpCalls     atomic.Int32
	zoneCalls     atomic.Int32
	gate          chan struct{} // si no es nil, GetEvents espera a que se cierre
	listErr       error

	mu         sync.Mutex
	listUsers  []string
	rsvps      map[string]map[string]string // userID -> eventID -> status
	bannerSets int
	events     []domain.Event
}

func newCatalogRepo() *catalogRepo {
	banner := "events/fiesta.jpg"
	avatar := "artists/dj.jpg"
	return &catalogRepo{
		events: []domain.Event{
			{ID: "e1", Title: "Fiesta", CinematicBannerURL: banner, GoingCount: 4,
				Artists: []domain.EventArtist{{ArtistID: "a1", Artist: &domain.Artist{ID: "a1", AvatarURL: &avatar}}}},
			{ID: "e2", Title: "After", GoingCount: 1},
		},
		rsvps: map[string]map[string]string{
			"ana":  {"e1": "going"},
			"beto": {"e2": "not_going"},
		},
	}
}

func (r *catalogRepo) GetEvents(ctx context.Context, _ domain.EventFilter, currentUserID string) ([]domain.Event, int, error) {
	r.listCalls.Add(1)
	r.mu.Lock()
	r.listUsers = append(r.listUsers, currentUserID)
	r.mu.Unlock()
	if r.gate != nil {
		select {
		case <-r.gate:
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		}
	}
	if r.listErr != nil {
		return nil, 0, r.listErr
	}
	events := make([]domain.Event, len(r.events))
	copy(events, r.events)
	// Como el repositorio real: con usuario, userRsvp viene completo.
	for i := range events {
		if status, ok := r.rsvps[currentUserID][events[i].ID]; ok {
			s := status
			events[i].UserRSVP = &s
		}
	}
	return events, 7, nil
}

func (r *catalogRepo) GetFeaturedEvents(context.Context, string) ([]domain.Event, error) {
	r.featuredCalls.Add(1)
	events := make([]domain.Event, len(r.events))
	copy(events, r.events)
	return events, nil
}

func (r *catalogRepo) GetEventZones(_ context.Context, country string) ([]domain.EventZone, error) {
	r.zoneCalls.Add(1)
	return []domain.EventZone{{Name: "zona " + country, Count: 1}}, nil
}

func (r *catalogRepo) GetUserRSVPs(_ context.Context, userID string, eventIDs []string) (map[string]string, error) {
	r.rsvpCalls.Add(1)
	result := make(map[string]string)
	for _, id := range eventIDs {
		if status, ok := r.rsvps[userID][id]; ok {
			result[id] = status
		}
	}
	return result, nil
}

func (r *catalogRepo) UpdateEventBanner(context.Context, string, string) error {
	r.mu.Lock()
	r.bannerSets++
	r.mu.Unlock()
	return nil
}

func cachedService(repo *catalogRepo, ttl time.Duration) (*EventService, *time.Time) {
	svc := NewEventService(repo, &fakeArtistRepo{}, nil, nil).(*EventService)
	UseCatalogCache(svc, ttl, 0)
	now := time.Date(2026, 12, 2, 22, 0, 0, 0, time.UTC)
	svc.catalog.now = func() time.Time { return now }
	return svc, &now
}

func rsvpOf(events []domain.Event, id string) string {
	for _, e := range events {
		if e.ID == id && e.UserRSVP != nil {
			return *e.UserRSVP
		}
	}
	return ""
}

func TestCatalogCacheServesTheSamePageUntilTheTTL(t *testing.T) {
	repo := newCatalogRepo()
	svc, now := cachedService(repo, 20*time.Second)
	ctx := context.Background()
	filter := domain.EventFilter{Limit: 12}

	for i := 0; i < 3; i++ {
		if _, total, err := svc.GetEvents(ctx, filter, ""); err != nil || total != 7 {
			t.Fatalf("get %d: total %d err %v", i, total, err)
		}
	}
	if repo.listCalls.Load() != 1 {
		t.Fatalf("expected one query within the TTL, got %d", repo.listCalls.Load())
	}
	// Otra combinación de filtros es otra entrada.
	if _, _, err := svc.GetEvents(ctx, domain.EventFilter{Limit: 12, Offset: 12}, ""); err != nil {
		t.Fatal(err)
	}
	if repo.listCalls.Load() != 2 {
		t.Fatalf("pagination must be part of the key: %d queries", repo.listCalls.Load())
	}

	*now = now.Add(21 * time.Second)
	if _, _, err := svc.GetEvents(ctx, filter, ""); err != nil {
		t.Fatal(err)
	}
	if repo.listCalls.Load() != 3 {
		t.Fatalf("an expired entry must be reloaded: %d queries", repo.listCalls.Load())
	}
}

func TestCatalogCacheNeverMixesUsers(t *testing.T) {
	repo := newCatalogRepo()
	svc, _ := cachedService(repo, time.Minute)
	ctx := context.Background()
	filter := domain.EventFilter{Limit: 12}

	ana, _, err := svc.GetEvents(ctx, filter, "ana")
	if err != nil {
		t.Fatal(err)
	}
	beto, _, err := svc.GetEvents(ctx, filter, "beto")
	if err != nil {
		t.Fatal(err)
	}
	anonymous, _, err := svc.GetEvents(ctx, filter, "")
	if err != nil {
		t.Fatal(err)
	}

	if rsvpOf(ana, "e1") != "going" || rsvpOf(ana, "e2") != "" {
		t.Fatalf("ana got someone else's rsvp: %q %q", rsvpOf(ana, "e1"), rsvpOf(ana, "e2"))
	}
	if rsvpOf(beto, "e2") != "not_going" || rsvpOf(beto, "e1") != "" {
		t.Fatalf("beto got someone else's rsvp: %q %q", rsvpOf(beto, "e1"), rsvpOf(beto, "e2"))
	}
	if rsvpOf(anonymous, "e1") != "" || rsvpOf(anonymous, "e2") != "" {
		t.Fatal("an anonymous request must not carry any rsvp")
	}
	if repo.listCalls.Load() != 1 {
		t.Fatalf("the shared page must be loaded once, got %d", repo.listCalls.Load())
	}
	for _, user := range repo.listUsers {
		if user != "" {
			t.Fatalf("the shared page must be loaded without a user, got %q", user)
		}
	}
	if repo.rsvpCalls.Load() != 2 {
		t.Fatalf("each signed-in request reads its own rsvps: %d", repo.rsvpCalls.Load())
	}
}

// Lo que un pedido le hace a su copia (decorar, completar userRsvp) no le llega al siguiente.
func TestCatalogCacheReturnsIndependentCopies(t *testing.T) {
	repo := newCatalogRepo()
	svc, _ := cachedService(repo, time.Minute)
	ctx := context.Background()

	first, _, _ := svc.GetEvents(ctx, domain.EventFilter{Limit: 12}, "ana")
	first[0].Title = "FIESTA"
	first[0].CinematicBannerURL = "https://signed.example/fiesta.jpg"
	signed := "https://signed.example/dj.jpg"
	first[0].Artists[0].Artist.AvatarURL = &signed

	second, _, _ := svc.GetEvents(ctx, domain.EventFilter{Limit: 12}, "")
	if second[0].Title != "Fiesta" || second[0].CinematicBannerURL != "events/fiesta.jpg" ||
		*second[0].Artists[0].Artist.AvatarURL != "artists/dj.jpg" || second[0].UserRSVP != nil {
		t.Fatalf("the cached page was modified by a previous request: %+v", second[0])
	}

	featured, _ := svc.GetFeaturedEvents(ctx, "UY")
	featured[0], featured[1] = featured[1], featured[0]
	again, _ := svc.GetFeaturedEvents(ctx, "UY")
	if again[0].ID != "e1" || repo.featuredCalls.Load() != 1 {
		t.Fatalf("featured order leaked between requests or was reloaded: %s, %d queries", again[0].ID, repo.featuredCalls.Load())
	}
}

func TestCatalogCacheJoinsConcurrentRequestsIntoOneQuery(t *testing.T) {
	repo := newCatalogRepo()
	repo.gate = make(chan struct{})
	svc, _ := cachedService(repo, time.Minute)

	const requests = 25
	var waiting sync.WaitGroup
	waiting.Add(requests)
	svc.catalog.waiting = waiting.Done

	var wg sync.WaitGroup
	errs := make(chan error, requests)
	for i := 0; i < requests; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			events, total, err := svc.GetEvents(context.Background(), domain.EventFilter{Limit: 12}, "")
			if err == nil && (total != 7 || len(events) != 2) {
				err = errors.New("unexpected page")
			}
			errs <- err
		}()
	}
	// La consulta no termina hasta que los 25 pedidos están esperando: todos se suman a la misma.
	waiting.Wait()
	close(repo.gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := repo.listCalls.Load(); got != 1 {
		t.Fatalf("expected a single query for %d simultaneous requests, got %d", requests, got)
	}
}

func TestCatalogCacheDoesNotStoreErrors(t *testing.T) {
	repo := newCatalogRepo()
	repo.listErr = errors.New("db down")
	svc, _ := cachedService(repo, time.Minute)
	if _, _, err := svc.GetEvents(context.Background(), domain.EventFilter{Limit: 12}, ""); err == nil {
		t.Fatal("expected the repository error")
	}
	repo.listErr = nil
	if _, _, err := svc.GetEvents(context.Background(), domain.EventFilter{Limit: 12}, ""); err != nil {
		t.Fatalf("a failed load must not be cached: %v", err)
	}
	if repo.listCalls.Load() != 2 {
		t.Fatalf("expected a retry after the error, got %d queries", repo.listCalls.Load())
	}
}

func TestCatalogCacheIsInvalidatedWhenEventsChange(t *testing.T) {
	repo := newCatalogRepo()
	svc, _ := cachedService(repo, time.Minute)
	ctx := context.Background()
	if _, _, err := svc.GetEvents(ctx, domain.EventFilter{Limit: 12}, ""); err != nil {
		t.Fatal(err)
	}
	if err := svc.UpdateEventBanner(ctx, "e1", "events/nuevo.jpg"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.GetEvents(ctx, domain.EventFilter{Limit: 12}, ""); err != nil {
		t.Fatal(err)
	}
	if repo.listCalls.Load() != 2 {
		t.Fatalf("a banner change must invalidate the catalog: %d queries", repo.listCalls.Load())
	}
}

func TestCatalogCacheDisabledKeepsThePerUserQuery(t *testing.T) {
	repo := newCatalogRepo()
	svc := NewEventService(repo, &fakeArtistRepo{}, nil, nil)
	UseCatalogCache(svc, 0, 0)
	events, _, err := svc.GetEvents(context.Background(), domain.EventFilter{Limit: 12}, "ana")
	if err != nil {
		t.Fatal(err)
	}
	if rsvpOf(events, "e1") != "going" || repo.rsvpCalls.Load() != 0 || repo.listUsers[0] != "ana" {
		t.Fatalf("without cache the original query must be used: users %v, rsvp calls %d", repo.listUsers, repo.rsvpCalls.Load())
	}
}

func TestCatalogCacheBoundsItsEntries(t *testing.T) {
	cache := newCatalogCache(time.Minute, 3)
	for i := 0; i < 10; i++ {
		key := eventsCacheKey(domain.EventFilter{Limit: 12, Offset: i})
		if _, err := cache.get(context.Background(), key, func(context.Context) (catalogPage, error) {
			return catalogPage{total: i}, nil
		}); err != nil {
			t.Fatal(err)
		}
		if len(cache.entries) > 3 {
			t.Fatalf("cache grew past its limit: %d", len(cache.entries))
		}
	}
}

func TestEventZonesAreCachedPerCountry(t *testing.T) {
	repo := newCatalogRepo()
	svc, _ := cachedService(repo, 20*time.Second)
	ctx := context.Background()
	for _, country := range []string{"UY", "AR", "UY", "AR"} {
		zones, err := svc.GetEventZones(ctx, country)
		if err != nil || len(zones) != 1 || zones[0].Name != "zona "+country {
			t.Fatalf("%s: %+v %v", country, zones, err)
		}
	}
	if calls := repo.zoneCalls.Load(); calls != 2 {
		t.Fatalf("una consulta por país, hubo %d", calls)
	}
	svc.catalog.invalidate()
	if _, err := svc.GetEventZones(ctx, "UY"); err != nil || repo.zoneCalls.Load() != 3 {
		t.Fatalf("al invalidar el catálogo se vuelven a pedir: %v, %d", err, repo.zoneCalls.Load())
	}
}

func TestEventsCacheKeyCoversEveryFilter(t *testing.T) {
	price, other := 100.0, 200.0
	free := true
	start := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	base := domain.EventFilter{Limit: 12}
	variants := []domain.EventFilter{
		{Limit: 12, Genre: "techno"}, {Limit: 12, Location: "UY"}, {Limit: 12, Country: "UY"}, {Limit: 12, Country: "AR"}, {Limit: 12, Zone: "UY"}, {Limit: 12, Query: "fiesta"},
		{Limit: 12, MinPrice: &price}, {Limit: 12, MaxPrice: &other}, {Limit: 12, IsFree: &free},
		{Limit: 12, StartDate: &start}, {Limit: 12, EndDate: &start}, {Limit: 12, FeaturedOnly: &free},
		{Limit: 12, SponsoredOnly: true}, {Limit: 24}, {Limit: 12, Offset: 12},
	}
	seen := map[string]bool{eventsCacheKey(base): true}
	for _, filter := range variants {
		key := eventsCacheKey(filter)
		if seen[key] {
			t.Fatalf("two different filters share the key %q", key)
		}
		seen[key] = true
	}
}
