package services

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLiveRankingCacheReusesFreshResultPerEvent(t *testing.T) {
	cache := newLiveRankingCache(3 * time.Second)
	now := time.Date(2026, 11, 28, 23, 0, 0, 0, time.UTC)
	cache.now = func() time.Time { return now }
	var loads int
	load := func(eventID string) func(context.Context) (map[string]interface{}, error) {
		return func(context.Context) (map[string]interface{}, error) {
			loads++
			return map[string]interface{}{"eventId": eventID, "load": loads}, nil
		}
	}

	first, _ := cache.get(context.Background(), "a", load("a"))
	second, _ := cache.get(context.Background(), "a", load("a"))
	if loads != 1 || first["load"] != second["load"] {
		t.Fatalf("expected the second call within the TTL to reuse the first result, loads=%d", loads)
	}
	if other, _ := cache.get(context.Background(), "b", load("b")); other["eventId"] != "b" || loads != 2 {
		t.Fatalf("expected a separate entry per event, got %v (loads=%d)", other, loads)
	}
	now = now.Add(3 * time.Second)
	if third, _ := cache.get(context.Background(), "a", load("a")); third["load"] != 3 {
		t.Fatalf("expected a reload once the TTL passed, got %v", third)
	}
}

func TestLiveRankingCacheDoesNotKeepErrors(t *testing.T) {
	cache := newLiveRankingCache(time.Minute)
	calls := 0
	failing := func(context.Context) (map[string]interface{}, error) { calls++; return nil, errors.New("db down") }
	if _, err := cache.get(context.Background(), "a", failing); err == nil {
		t.Fatal("expected the error to be returned")
	}
	if _, err := cache.get(context.Background(), "a", func(context.Context) (map[string]interface{}, error) {
		calls++
		return map[string]interface{}{}, nil
	}); err != nil || calls != 2 {
		t.Fatalf("expected a retry after an error, calls=%d err=%v", calls, err)
	}
}

func TestLiveRankingCacheJoinsConcurrentRequests(t *testing.T) {
	cache := newLiveRankingCache(time.Minute)
	release := make(chan struct{})
	var loads atomic.Int32
	load := func(context.Context) (map[string]interface{}, error) {
		loads.Add(1)
		<-release
		return map[string]interface{}{"ok": true}, nil
	}
	var wg sync.WaitGroup
	results := make(chan map[string]interface{}, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			value, err := cache.get(context.Background(), "a", load)
			if err != nil {
				t.Error(err)
			}
			results <- value
		}()
	}
	// Dejar que todas lleguen a esperar la misma consulta antes de liberarla.
	deadline := time.Now().Add(2 * time.Second)
	for {
		cache.mu.Lock()
		waiting := cache.inflight["a"] != nil
		cache.mu.Unlock()
		if waiting || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	close(results)
	if loads.Load() != 1 {
		t.Fatalf("expected one database query for 20 simultaneous requests, got %d", loads.Load())
	}
	for value := range results {
		if value["ok"] != true {
			t.Fatalf("unexpected value %v", value)
		}
	}
}

func TestLiveRankingCacheFinishesQueryWhenFirstCallerCancels(t *testing.T) {
	cache := newLiveRankingCache(time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	var sawCanceled bool
	_, err := cache.get(ctx, "a", func(loadCtx context.Context) (map[string]interface{}, error) {
		cancel()
		sawCanceled = loadCtx.Err() != nil
		return map[string]interface{}{"ok": true}, nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected the canceled caller to get context.Canceled, got %v", err)
	}
	if sawCanceled {
		t.Fatal("the shared query must not inherit the caller's cancellation")
	}
	value, err := cache.get(context.Background(), "a", func(context.Context) (map[string]interface{}, error) {
		t.Fatal("expected the finished query to be cached")
		return nil, nil
	})
	if err != nil || value["ok"] != true {
		t.Fatalf("unexpected cached value %v (%v)", value, err)
	}
}

func TestLiveRankingCacheStaysBounded(t *testing.T) {
	cache := newLiveRankingCache(time.Minute)
	for i := 0; i < liveRankingMaxEntries*2; i++ {
		id := time.Duration(i).String()
		if _, err := cache.get(context.Background(), id, func(context.Context) (map[string]interface{}, error) {
			return map[string]interface{}{}, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if len(cache.entries) > liveRankingMaxEntries {
		t.Fatalf("cache grew to %d entries", len(cache.entries))
	}
}
