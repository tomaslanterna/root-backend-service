package services

import (
	"context"
	"sync"
	"time"
)

// liveRankingCacheTTL: el ranking en vivo de una fiesta se pide cada 6 s por cada persona que lo mira
// (EventLiveRankingModal) y cada pedido agrega event_attendance y dance_sessions de toda la fiesta. Con un
// caché de 3 s por fiesta, la base hace como mucho una consulta cada 3 s por fiesta, sin importar cuánta gente
// mire. El frontend ya suma en el momento los pasos propios de quien mira, así que 3 s de atraso no se notan.
const liveRankingCacheTTL = 3 * time.Second

// liveRankingQueryTimeout limita la consulta compartida, que no depende del pedido que la disparó.
const liveRankingQueryTimeout = 10 * time.Second

// liveRankingMaxEntries evita que el mapa crezca sin límite con ids inventados.
const liveRankingMaxEntries = 512

type liveRankingEntry struct {
	value   map[string]interface{}
	expires time.Time
}

type liveRankingCall struct {
	done  chan struct{}
	value map[string]interface{}
	err   error
}

// liveRankingCache guarda el último ranking de cada fiesta por unos segundos y junta los pedidos simultáneos
// en una sola consulta. Los errores no se guardan. El valor devuelto se comparte entre pedidos: es de solo lectura.
type liveRankingCache struct {
	ttl      time.Duration
	now      func() time.Time
	mu       sync.Mutex
	entries  map[string]liveRankingEntry
	inflight map[string]*liveRankingCall
}

func newLiveRankingCache(ttl time.Duration) *liveRankingCache {
	return &liveRankingCache{
		ttl:      ttl,
		now:      time.Now,
		entries:  make(map[string]liveRankingEntry),
		inflight: make(map[string]*liveRankingCall),
	}
}

func (c *liveRankingCache) get(ctx context.Context, eventID string, load func(context.Context) (map[string]interface{}, error)) (map[string]interface{}, error) {
	if c == nil || c.ttl <= 0 {
		return load(ctx)
	}
	c.mu.Lock()
	if entry, ok := c.entries[eventID]; ok && c.now().Before(entry.expires) {
		c.mu.Unlock()
		return entry.value, nil
	}
	if call, ok := c.inflight[eventID]; ok {
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.value, call.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	call := &liveRankingCall{done: make(chan struct{})}
	c.inflight[eventID] = call
	c.mu.Unlock()

	// La consulta sigue aunque el primer pedido se cancele: otros pueden estar esperándola.
	loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), liveRankingQueryTimeout)
	call.value, call.err = load(loadCtx)
	cancel()

	c.mu.Lock()
	delete(c.inflight, eventID)
	if call.err == nil {
		now := c.now()
		if len(c.entries) >= liveRankingMaxEntries {
			for id, entry := range c.entries {
				if !now.Before(entry.expires) {
					delete(c.entries, id)
				}
			}
			if len(c.entries) >= liveRankingMaxEntries {
				c.entries = make(map[string]liveRankingEntry)
			}
		}
		c.entries[eventID] = liveRankingEntry{value: call.value, expires: now.Add(c.ttl)}
	}
	c.mu.Unlock()
	close(call.done)

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
		return call.value, call.err
	}
}
