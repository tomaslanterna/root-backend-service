package eventimport

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"root-backend-service/internal/core/domain"
)

// Store is the database side of the importer.
type Store interface {
	Upcoming(ctx context.Context, from, to time.Time) ([]Existing, error)
	Venues(ctx context.Context) (map[string]KnownVenue, error)
	Insert(ctx context.Context, ev NewEvent) (string, error)
}

// SQLStore implements Store on PostgreSQL.
type SQLStore struct{ DB *sql.DB }

const importLockID = 7_302_024_117

// Lock stops two imports from running at the same time. The returned function
// releases it.
func (s *SQLStore) Lock(ctx context.Context) (func(), bool, error) {
	conn, err := s.DB.Conn(ctx)
	if err != nil {
		return nil, false, err
	}
	var got bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, importLockID).Scan(&got); err != nil || !got {
		conn.Close()
		return nil, false, err
	}
	return func() {
		_, _ = conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, importLockID)
		conn.Close()
	}, true, nil
}

// Upcoming no mira los eventos de prueba (events.test_only): el importador nunca deduplica ni actualiza contra ellos.
func (s *SQLStore) Upcoming(ctx context.Context, from, to time.Time) ([]Existing, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT id::text, title, location, date, COALESCE(source_url, ''), COALESCE(ticket_url, ''), COALESCE(country, ''),
			latitude::float8, longitude::float8
		FROM events WHERE date >= $1 AND date <= $2 AND NOT test_only`, from.AddDate(0, 0, -1), to.AddDate(0, 0, 1))
	if err != nil {
		return nil, fmt.Errorf("leyendo eventos existentes: %w", err)
	}
	defer rows.Close()
	var out []Existing
	for rows.Next() {
		var e Existing
		var lat, lng sql.NullFloat64
		if err := rows.Scan(&e.ID, &e.Title, &e.Location, &e.Date, &e.SourceURL, &e.TicketURL, &e.Country, &lat, &lng); err != nil {
			return nil, err
		}
		if lat.Valid && lng.Valid {
			e.Lat, e.Lng, e.HasPoint = lat.Float64, lng.Float64, true
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Venues returns the coordinates already stored for each venue, keyed by
// venueKey (country and name): the verified venues under each of their aliases
// (root_venue_key in SQL is normalize here) and, for the rest, the last event
// held there. Events with no country are Uruguayan. Test
// events (events.test_only) are left out: their point can be someone's home.
func (s *SQLStore) Venues(ctx context.Context) (map[string]KnownVenue, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT DISTINCT ON (COALESCE(NULLIF(country, ''), 'UY'), lower(location)) COALESCE(NULLIF(country, ''), 'UY'), location,
			latitude::float8, longitude::float8, COALESCE(city, ''), COALESCE(department, '')
		FROM events WHERE latitude IS NOT NULL AND longitude IS NOT NULL AND NOT test_only
		ORDER BY COALESCE(NULLIF(country, ''), 'UY'), lower(location), created_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("leyendo venues conocidos: %w", err)
	}
	defer rows.Close()
	out := map[string]KnownVenue{}
	for rows.Next() {
		var country, name string
		var v KnownVenue
		if err := rows.Scan(&country, &name, &v.Lat, &v.Lng, &v.City, &v.Department); err != nil {
			return nil, err
		}
		if c, ok := CountryByCode(country); ok && c.Contains(v.Lat, v.Lng) {
			out[venueKey(c.Code, name)] = v
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	verified, err := s.DB.QueryContext(ctx, `
		SELECT v.id::text, a.country, a.alias, v.latitude::float8, v.longitude::float8, COALESCE(v.city, ''), COALESCE(v.department, '')
		FROM venue_aliases a JOIN venues v ON v.id = a.venue_id WHERE v.verified_at IS NOT NULL`)
	if err != nil {
		return nil, fmt.Errorf("leyendo lugares verificados: %w", err)
	}
	defer verified.Close()
	for verified.Next() {
		var country, alias string
		var v KnownVenue
		if err := verified.Scan(&v.ID, &country, &alias, &v.Lat, &v.Lng, &v.City, &v.Department); err != nil {
			return nil, err
		}
		out[venueKey(country, alias)] = v
	}
	return out, verified.Err()
}

// KnownArtists returns the normalized names of the artists already linked to
// an event (root only lists electronic music), for the genre filter. Names
// shorter than 4 letters are left out: too easy to find by chance.
func (s *SQLStore) KnownArtists(ctx context.Context) (map[string]bool, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT DISTINCT a.name FROM artists a JOIN event_artists ea ON ea.artist_id = a.id
		WHERE COALESCE(a.is_example, false) = false`)
	if err != nil {
		return nil, fmt.Errorf("leyendo artistas conocidos: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		if key := normalize(name); len(key) >= 4 {
			out[key] = true
		}
	}
	return out, rows.Err()
}

// storedDepartment is the name events.department uses for a department. The
// location filter of the app matches that column, and there Maldonado goes by
// "Punta del Este". Argentine zones are stored as they are.
func storedDepartment(department string) string {
	if department == "Maldonado" {
		return "Punta del Este"
	}
	return department
}

func (s *SQLStore) Insert(ctx context.Context, ev NewEvent) (string, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()

	var tiers any
	var price any
	if len(ev.Tiers) > 0 {
		raw, err := json.Marshal(ev.Tiers)
		if err != nil {
			return "", err
		}
		tiers = string(raw)
		price = fromPrice(ev.Tiers)
	}
	var lat, lng, dept, city, venueID any
	if ev.HasPlace {
		venueID = nullIfEmpty(ev.Place.VenueID)
		lat, lng = ev.Place.Lat, ev.Place.Lng
		dept, city = nullIfEmpty(storedDepartment(ev.Place.Department)), nullIfEmpty(firstNonEmpty(ev.Place.City, ev.City))
	} else {
		city = nullIfEmpty(ev.City)
	}
	var fetched any
	if ev.TiersFetched {
		fetched = time.Now()
	}

	var id string
	err = tx.QueryRowContext(ctx, `
		INSERT INTO events (title, date, end_date, location, department, country, city, latitude, longitude,
			cinematic_banner_url, description, lineup, genre, price, is_featured,
			ticket_tiers, ticket_source, ticket_url, ticket_info_fetched_at, source_url, venue_id)
		VALUES ($1, $2::timestamp, $3, $4, $5, $19, $6, $7, $8, $9, $10, $11, $12, $13, false,
			NULLIF($14, '')::jsonb, $15, $16, $17, $18, $20::uuid)
		RETURNING id::text`,
		ev.Title, ev.StartsAt.Format("2006-01-02 15:04:05"), ev.EndsAt, ev.VenueName, dept, city, lat, lng,
		nullIfEmpty(ev.BannerKey), ev.Description, pq.Array(nonNil(ev.Lineup)), nullIfEmpty(ev.Genre), price,
		tiers, nullIfEmpty(ev.TicketSource), nullIfEmpty(ev.TicketURL), fetched, nullIfEmpty(ev.SourceURL),
		countryOrDefault(ev.Country).Code, venueID,
	).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("insertando evento %q: %w", ev.Title, err)
	}
	for _, name := range ev.Lineup {
		artistID, err := artistFor(ctx, tx, name, ev.Genre)
		if err != nil {
			return "", err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO event_artists (event_id, artist_id, is_headliner) VALUES ($1, $2, false)
			ON CONFLICT (event_id, artist_id) DO NOTHING`, id, artistID); err != nil {
			return "", fmt.Errorf("vinculando artista %q: %w", name, err)
		}
	}
	return id, tx.Commit()
}

// artistFor reuses an artist with the same name or creates it.
func artistFor(ctx context.Context, tx *sql.Tx, name, genre string) (string, error) {
	var id string
	err := tx.QueryRowContext(ctx, `
		SELECT id::text FROM artists WHERE lower(name) = lower($1) AND COALESCE(is_example, false) = false
		ORDER BY created_at LIMIT 1`, name).Scan(&id)
	if err == nil {
		return id, nil
	}
	if err != sql.ErrNoRows {
		return "", fmt.Errorf("buscando artista %q: %w", name, err)
	}
	id = uuid.NewString()
	genres := []string{}
	if genre != "" {
		genres = []string{genre}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO artists (id, name, artist_type, genres) VALUES ($1, $2, 'DJ', $3)`,
		id, name, pq.Array(genres)); err != nil {
		return "", fmt.Errorf("creando artista %q: %w", name, err)
	}
	return id, nil
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// fromPrice es el precio "desde" de un evento: el lote más barato que está a la venta. No cuenta cortesías,
// canjes ni lotes sin precio conocido (si no, el evento sale "Gratis"). nil si no hay ninguno. Solo compara
// lotes en la moneda del primero con precio: 50 USD no es "menos" que 2000 UYU.
func fromPrice(tiers []Tier) any {
	var price any
	currency := ""
	for _, t := range tiers {
		if domain.IsCourtesyTier(t.Name) || domain.IsExchangeTier(t.Name) || t.Price == nil || t.SoldOut {
			continue
		}
		if currency == "" {
			currency = t.Currency
		}
		if t.Currency != currency {
			continue
		}
		if price == nil || *t.Price < price.(float64) {
			price = *t.Price
		}
	}
	return price
}
