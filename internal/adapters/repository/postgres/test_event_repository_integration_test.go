package postgres

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// Eventos de prueba ocultos. Opt-in, en un esquema aleatorio que se borra al terminar:
//
//	EVENTS_TEST_DATABASE_URL=postgres://... go test ./internal/adapters/repository/postgres -run TestTestEventsPostgres -v
func TestTestEventsPostgresIntegration(t *testing.T) {
	dsn := os.Getenv("EVENTS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set EVENTS_TEST_DATABASE_URL to run the PostgreSQL integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := "test_events_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+pq.QuoteIdentifier(schema)); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec(`DROP SCHEMA ` + pq.QuoteIdentifier(schema) + ` CASCADE`)
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	params := parsed.Query()
	params.Set("options", "-c search_path="+schema)
	parsed.RawQuery = params.Encode()
	db, err := sql.Open("postgres", parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var active string
	if err := db.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&active); err != nil || active != schema {
		t.Fatalf("refusing writes: expected isolated schema %s, got %s (%v)", schema, active, err)
	}

	for _, stmt := range []string{
		`CREATE TABLE users (id UUID PRIMARY KEY, username TEXT)`,
		`CREATE TABLE events (id UUID PRIMARY KEY DEFAULT gen_random_uuid(), title TEXT NOT NULL, producer_id UUID,
			date TIMESTAMP NOT NULL, end_date TIMESTAMPTZ, location TEXT, latitude DOUBLE PRECISION, longitude DOUBLE PRECISION,
			cinematic_banner_url TEXT, description TEXT, lineup TEXT[], genre TEXT, price NUMERIC(10,2), is_featured BOOLEAN,
			created_at TIMESTAMP, ticket_tiers JSONB, ticket_source TEXT, ticket_url TEXT, ticket_info_fetched_at TIMESTAMP,
			geofence_radius_meters INTEGER, slug TEXT, department TEXT, country TEXT,
			sponsored_position SMALLINT, test_only BOOLEAN NOT NULL DEFAULT false)`,
		`CREATE TABLE event_testers (user_id UUID PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE, created_at TIMESTAMPTZ NOT NULL DEFAULT NOW())`,
		`CREATE TABLE event_rsvps (user_id UUID NOT NULL, event_id UUID NOT NULL REFERENCES events(id), status TEXT,
			created_at TIMESTAMP DEFAULT NOW(), PRIMARY KEY (user_id, event_id))`,
		`CREATE TABLE event_attendance (user_id UUID NOT NULL, event_id UUID NOT NULL REFERENCES events(id) ON DELETE RESTRICT,
			confirmed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(), source TEXT NOT NULL, PRIMARY KEY (user_id, event_id))`,
		`CREATE TABLE event_surveys (id UUID PRIMARY KEY, user_id UUID NOT NULL, event_id UUID NOT NULL,
			FOREIGN KEY (user_id, event_id) REFERENCES event_attendance (user_id, event_id))`,
		`CREATE TABLE dance_sessions (id UUID PRIMARY KEY, user_id UUID NOT NULL, event_id UUID NOT NULL REFERENCES events(id),
			steps_count INTEGER NOT NULL DEFAULT 0, start_time TIMESTAMPTZ, end_time TIMESTAMPTZ, is_validated BOOLEAN,
			created_at TIMESTAMPTZ, UNIQUE (user_id, event_id))`,
		`CREATE TABLE event_swipes (id UUID PRIMARY KEY DEFAULT gen_random_uuid(), event_id UUID REFERENCES events(id), user_id UUID)`,
		`CREATE TABLE comments (id UUID PRIMARY KEY DEFAULT gen_random_uuid(), target_type TEXT, target_id UUID)`,
		`CREATE TABLE squads (id UUID PRIMARY KEY DEFAULT gen_random_uuid(), event_id UUID REFERENCES events(id), type TEXT)`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	tester, other := uuid.NewString(), uuid.NewString()
	if _, err := db.ExecContext(ctx, `INSERT INTO users (id, username) VALUES ($1, 'tester'), ($2, 'otra')`, tester, other); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO event_testers (user_id) VALUES ($1)`, tester); err != nil {
		t.Fatal(err)
	}
	// Dos fiestas iguales mañana en Montevideo: una normal y una de prueba.
	normal, hidden := uuid.NewString(), uuid.NewString()
	for _, e := range []struct {
		id, slug string
		testOnly bool
	}{{normal, "fiesta-normal", false}, {hidden, "fiesta-oculta", true}} {
		if _, err := db.ExecContext(ctx, `INSERT INTO events (id, title, date, location, latitude, longitude, slug, department, country, test_only)
			VALUES ($1, 'Fiesta ' || $2, (NOW() AT TIME ZONE 'America/Montevideo') + INTERVAL '1 day', 'Lugar', -34.9, -56.16, $2, 'Montevideo', 'UY', $3)`,
			e.id, e.slug, e.testOnly); err != nil {
			t.Fatal(err)
		}
	}

	events := &EventRepository{db: db}
	list, total, err := events.GetEvents(ctx, domain.EventFilter{Country: "UY"}, other)
	if err != nil || total != 1 || len(list) != 1 || list[0].ID != normal {
		t.Fatalf("GetEvents = %+v, %d, %v", list, total, err)
	}
	if list, _, err := events.GetEvents(ctx, domain.EventFilter{Country: "UY"}, tester); err != nil || len(list) != 1 || list[0].ID != normal {
		t.Fatalf("GetEvents for the tester = %+v, %v (the list never shows test events)", list, err)
	}
	if found, err := events.SearchEvents(ctx, "fiesta"); err != nil || len(found) != 1 || found[0].ID != normal {
		t.Fatalf("SearchEvents = %+v, %v", found, err)
	}
	if zones, err := events.GetEventZones(ctx, "UY"); err != nil || len(zones) != 1 || zones[0].Count != 1 {
		t.Fatalf("GetEventZones = %+v, %v", zones, err)
	}
	for _, key := range []string{hidden, "fiesta-oculta"} {
		for _, viewer := range []string{other, ""} {
			if event, err := events.GetEventByID(ctx, key, viewer); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("GetEventByID(%s, %q) = %+v, %v; want ErrNoRows", key, viewer, event, err)
			}
		}
	}
	if event, err := events.GetEventByID(ctx, "fiesta-oculta", tester); err != nil || event.ID != hidden || !event.TestOnly {
		t.Fatalf("GetEventByID for the tester = %+v, %v", event, err)
	}
	if event, err := events.GetEventByID(ctx, normal, other); err != nil || event.TestOnly {
		t.Fatalf("GetEventByID(normal) = %+v, %v", event, err)
	}

	repo := NewTestEventRepository(db)
	if ok, err := repo.IsEventTester(ctx, tester); err != nil || !ok {
		t.Fatalf("IsEventTester(tester) = %v, %v", ok, err)
	}
	if ok, err := repo.IsEventTester(ctx, other); err != nil || ok {
		t.Fatalf("IsEventTester(other) = %v, %v", ok, err)
	}
	for _, c := range []struct {
		event, user string
		want        bool
	}{{hidden, other, false}, {hidden, "", false}, {hidden, tester, true}, {normal, other, true}, {uuid.NewString(), other, true}, {"no-uuid", other, true}} {
		if got, err := repo.EventVisibleTo(ctx, c.event, c.user); err != nil || got != c.want {
			t.Fatalf("EventVisibleTo(%s, %q) = %v, %v; want %v", c.event, c.user, got, err, c.want)
		}
	}

	// Una fiesta de prueba en curso: empezó hace una hora (hora de Montevideo) y termina en cuatro.
	var nowLocal time.Time
	if err := db.QueryRowContext(ctx, `SELECT date_trunc('minute', NOW() AT TIME ZONE 'America/Montevideo')`).Scan(&nowLocal); err != nil {
		t.Fatal(err)
	}
	start, end := nowLocal.Add(-time.Hour), nowLocal.Add(4*time.Hour)
	created, err := repo.CreateTestEvent(ctx, tester, domain.NewTestEvent{Title: "En casa", StartsAt: start, EndsAt: end,
		Latitude: -34.91, Longitude: -56.17, GeofenceRadiusMeters: 150, Location: domain.TestEventDefaultLocation})
	if err != nil || !created.TestOnly || created.UserRSVP == nil || *created.UserRSVP != "going" || created.Country == nil || *created.Country != "UY" {
		t.Fatalf("CreateTestEvent = %+v, %v", created, err)
	}
	// Misma convención que el importador: date es la hora local sin zona y end_date esa hora etiquetada como UTC.
	var storedDate, storedEnd string
	if err := db.QueryRowContext(ctx, `SELECT date::text, (end_date AT TIME ZONE 'UTC')::text FROM events WHERE id = $1`, created.ID).
		Scan(&storedDate, &storedEnd); err != nil {
		t.Fatal(err)
	}
	if storedDate != start.Format(wallClockLayout) || storedEnd != end.Format(wallClockLayout) {
		t.Fatalf("stored date %s / end %s, want %s / %s", storedDate, storedEnd, start.Format(wallClockLayout), end.Format(wallClockLayout))
	}
	// live-status la encuentra para el tester parado en el lugar (solo mira fiestas con "voy").
	if live, _, err := events.GetLiveEventStatus(ctx, tester, -34.91, -56.17); err != nil || live.ID != created.ID {
		t.Fatalf("GetLiveEventStatus = %+v, %v", live, err)
	}
	if listed, err := repo.ListTestEvents(ctx, tester, nowLocal.Add(-domain.TestEventListKeepAfterEnded)); err != nil || len(listed) != 2 ||
		listed[0].ID != hidden || listed[1].ID != created.ID {
		t.Fatalf("ListTestEvents = %+v, %v", listed, err)
	}

	if err := repo.DeleteTestEvent(ctx, normal); !errors.Is(err, domain.ErrEventNotFound) {
		t.Fatalf("DeleteTestEvent(normal) = %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO event_surveys (id, user_id, event_id) VALUES ($1, $2, $3)`, uuid.NewString(), tester, created.ID); err != nil {
		t.Fatal(err)
	}
	if err := repo.DeleteTestEvent(ctx, created.ID); err != nil {
		t.Fatalf("DeleteTestEvent = %v", err)
	}
	var left int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM events WHERE id = $1) + (SELECT COUNT(*) FROM event_attendance WHERE event_id = $1)
		+ (SELECT COUNT(*) FROM dance_sessions WHERE event_id = $1) + (SELECT COUNT(*) FROM event_rsvps WHERE event_id = $1)`, created.ID).Scan(&left); err != nil || left != 0 {
		t.Fatalf("rows left after delete: %d (%v)", left, err)
	}
	var normalLeft int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM events WHERE id = $1`, normal).Scan(&normalLeft); err != nil || normalLeft != 1 {
		t.Fatalf("the normal event must stay: %d (%v)", normalLeft, err)
	}
}
