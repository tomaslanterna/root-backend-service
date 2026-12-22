package event

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"root-backend-service/internal/core/domain"
)

// DefaultCatalogCacheTTL: el catálogo (GET /v1/events y /v1/events/featured) se pide en cada apertura de la app y
// cambia poco. 20 s de atraso en contadores o en un evento recién publicado no se notan; en un pico ahorran el
// COUNT(*) y el listado con los RSVP de cada pedido.
const DefaultCatalogCacheTTL = 20 * time.Second

// DefaultCatalogCacheMaxEntries limita las combinaciones de filtros guardadas (la búsqueda por texto genera muchas).
const DefaultCatalogCacheMaxEntries = 256

// catalogLoadTimeout limita la consulta compartida, que no depende del pedido que la disparó.
const catalogLoadTimeout = 10 * time.Second

// catalogPage es la parte del listado que es igual para todos: se carga sin usuario (userRsvp vacío).
type catalogPage struct {
	events []domain.Event
	total  int
	// zones solo viene en la entrada de GetEventZones.
	zones []domain.EventZone
}

type catalogEntry struct {
	page    catalogPage
	expires time.Time
}

// catalogCache guarda por unos segundos la parte pública del catálogo de eventos y junta en una sola consulta los
// pedidos iguales que llegan a la vez (singleflight). Nunca guarda datos de una persona: lo personal (userRsvp, el
// orden por intereses) se calcula en cada pedido sobre una copia. Los errores no se guardan.
type catalogCache struct {
	ttl        time.Duration
	maxEntries int
	now        func() time.Time
	group      singleflight.Group
	// waiting, si no es nil, se llama cuando un pedido queda esperando una carga (solo lo usan los tests).
	waiting func()

	mu      sync.Mutex
	entries map[string]catalogEntry
	// generation sube con cada invalidación: una carga que empezó antes no guarda su resultado viejo.
	generation uint64
}

func newCatalogCache(ttl time.Duration, maxEntries int) *catalogCache {
	if maxEntries <= 0 {
		maxEntries = DefaultCatalogCacheMaxEntries
	}
	return &catalogCache{ttl: ttl, maxEntries: maxEntries, now: time.Now, entries: make(map[string]catalogEntry)}
}

// get devuelve la página guardada o la carga. El valor devuelto se comparte entre pedidos: es de solo lectura
// (quien lo use tiene que copiarlo con cloneEvents antes de modificarlo).
func (c *catalogCache) get(ctx context.Context, key string, load func(context.Context) (catalogPage, error)) (catalogPage, error) {
	if c == nil || c.ttl <= 0 {
		return load(ctx)
	}
	c.mu.Lock()
	if entry, ok := c.entries[key]; ok && c.now().Before(entry.expires) {
		c.mu.Unlock()
		return entry.page, nil
	}
	generation := c.generation
	c.mu.Unlock()

	// La generación va en la clave: después de invalidar, nadie se suma a una carga anterior.
	flightKey := strconv.FormatUint(generation, 10) + "|" + key
	result := c.group.DoChan(flightKey, func() (interface{}, error) {
		// La consulta sigue aunque el primer pedido se cancele: otros pueden estar esperándola.
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), catalogLoadTimeout)
		defer cancel()
		page, err := load(loadCtx)
		if err != nil {
			return nil, err
		}
		c.store(key, page, generation)
		return page, nil
	})
	if c.waiting != nil {
		c.waiting()
	}
	select {
	case res := <-result:
		if res.Err != nil {
			return catalogPage{}, res.Err
		}
		return res.Val.(catalogPage), nil
	case <-ctx.Done():
		return catalogPage{}, ctx.Err()
	}
}

func (c *catalogCache) store(key string, page catalogPage, generation uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if generation != c.generation {
		return
	}
	now := c.now()
	if _, exists := c.entries[key]; !exists && len(c.entries) >= c.maxEntries {
		for k, entry := range c.entries {
			if !now.Before(entry.expires) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= c.maxEntries {
			// Memoria acotada: si todo sigue vigente, se vacía (el costo es volver a consultar).
			c.entries = make(map[string]catalogEntry)
		}
	}
	c.entries[key] = catalogEntry{page: page, expires: now.Add(c.ttl)}
}

// invalidate descarta todo lo guardado (por ejemplo, después de cargar eventos o cambiar un banner).
func (c *catalogCache) invalidate() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.entries = make(map[string]catalogEntry)
	c.generation++
	c.mu.Unlock()
}

// eventsCacheKey identifica una consulta de GET /v1/events: todos los filtros y la paginación.
func eventsCacheKey(filter domain.EventFilter) string {
	return fmt.Sprintf("events|c=%q|z=%q|g=%q|l=%q|q=%q|min=%s|max=%s|free=%s|from=%s|to=%s|feat=%s|spons=%t|limit=%d|offset=%d",
		filter.Country, filter.Zone, filter.Genre, filter.Location, filter.Query,
		optionalFloat(filter.MinPrice), optionalFloat(filter.MaxPrice), optionalBool(filter.IsFree),
		optionalTime(filter.StartDate), optionalTime(filter.EndDate), optionalBool(filter.FeaturedOnly),
		filter.SponsoredOnly, filter.Limit, filter.Offset)
}

func featuredCacheKey(country string) string {
	return fmt.Sprintf("featured|c=%q", country)
}

func zonesCacheKey(country string) string {
	return fmt.Sprintf("zones|c=%q", country)
}

func optionalFloat(v *float64) string {
	if v == nil {
		return "-"
	}
	return strconv.FormatFloat(*v, 'g', -1, 64)
}

func optionalBool(v *bool) string {
	if v == nil {
		return "-"
	}
	return strconv.FormatBool(*v)
}

func optionalTime(v *time.Time) string {
	if v == nil {
		return "-"
	}
	return v.UTC().Format(time.RFC3339Nano)
}

// cloneEvents copia los eventos guardados para que cada pedido pueda completarlos (userRsvp) y decorarlos (título
// en mayúsculas, URLs firmadas de banner y de artistas) sin tocar la copia compartida. Los slices que nadie
// modifica (lineup, tandas) se comparten.
func cloneEvents(events []domain.Event) []domain.Event {
	cloned := make([]domain.Event, len(events))
	copy(cloned, events)
	for i := range cloned {
		cloned[i].UserRSVP = nil
		if len(cloned[i].Artists) > 0 {
			artists := make([]domain.EventArtist, len(cloned[i].Artists))
			copy(artists, cloned[i].Artists)
			for j := range artists {
				if artists[j].Artist != nil {
					artist := *artists[j].Artist
					artists[j].Artist = &artist
				}
			}
			cloned[i].Artists = artists
		}
	}
	return cloned
}
