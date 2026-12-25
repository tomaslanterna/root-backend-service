package postgres

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// Opt-in, en un esquema aleatorio:
//
//	DANCE_TEST_DATABASE_URL=postgres://... go test ./internal/adapters/repository/postgres -run TestListUpcomingGoingEvents -v
func TestListUpcomingGoingEventsPostgres(t *testing.T) {
	dsn := os.Getenv("DANCE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set DANCE_TEST_DATABASE_URL to run the PostgreSQL integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := "upcoming_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+pq.QuoteIdentifier(schema)); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec(`DROP SCHEMA ` + pq.QuoteIdentifier(schema) + ` CASCADE`)
	parsed, _ := url.Parse(dsn)
	params := parsed.Query()
	params.Set("options", "-c search_path="+schema)
	parsed.RawQuery = params.Encode()
	db, err := sql.Open("postgres", parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for _, stmt := range []string{
		`CREATE TABLE events (id UUID PRIMARY KEY, title TEXT, producer_id UUID, date TIMESTAMP NOT NULL, end_date TIMESTAMPTZ,
			location TEXT, latitude DOUBLE PRECISION, longitude DOUBLE PRECISION, cinematic_banner_url TEXT, description TEXT,
			lineup TEXT[], genre TEXT, price DOUBLE PRECISION, is_featured BOOLEAN, created_at TIMESTAMP,
			ticket_tiers JSONB, ticket_source TEXT, ticket_url TEXT, ticket_info_fetched_at TIMESTAMPTZ,
			geofence_radius_meters INTEGER, slug TEXT)`,
		`CREATE TABLE event_rsvps (user_id UUID, event_id UUID, status TEXT)`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	user := uuid.NewString()
	// `date` es la hora local de Montevideo sin zona; las horas son relativas a "ahora" en Montevideo.
	add := func(title string, startIn time.Duration, endIn *time.Duration, status string, withLocation bool) {
		id := uuid.NewString()
		var lat, lng interface{}
		if withLocation {
			lat, lng = -34.9, -56.2
		}
		var end interface{}
		if endIn != nil {
			// end_date guarda la hora local como si fuera UTC.
			if err := db.QueryRowContext(ctx, `SELECT ((NOW() AT TIME ZONE 'America/Montevideo') + $1::interval) AT TIME ZONE 'UTC'`,
				(*endIn).String()).Scan(&end); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO events (id, title, date, end_date, location, latitude, longitude, geofence_radius_meters, slug)
			VALUES ($1, $2, (NOW() AT TIME ZONE 'America/Montevideo') + $3::interval, $4, 'x', $5, $6, 200, $2)`,
			id, title, startIn.String(), end, lat, lng); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO event_rsvps VALUES ($1, $2, $3)`, user, id, status); err != nil {
			t.Fatal(err)
		}
	}
	hours := func(h float64) *time.Duration { d := time.Duration(h * float64(time.Hour)); return &d }

	add("en-curso", -2*time.Hour, nil, "going", true)                // empezó hace 2 h, sin fin: dura 7 h
	add("despues-de-medianoche", 5*time.Hour, nil, "going", true)    // en 5 h
	add("termino", -8*time.Hour, nil, "going", true)                 // 7 h por defecto: ya terminó
	add("termino-con-fin", -3*time.Hour, hours(-0.5), "going", true) // fin hace media hora
	add("lejos", 30*time.Hour, nil, "going", true)                   // fuera de la ventana de 24 h
	add("no-voy", time.Hour, nil, "not_going", true)                 // sin "voy"
	add("sin-ubicacion", time.Hour, nil, "going", false)             // sin coordenadas no hay geocerca

	repo := &EventRepository{db: db}
	events, err := repo.ListUpcomingGoingEvents(ctx, user, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range events {
		got = append(got, e.Title)
		if e.GeofenceRadiusMeters == nil || *e.GeofenceRadiusMeters != 200 || e.Latitude == nil {
			t.Fatalf("%s sin geocerca: %+v", e.Title, e)
		}
	}
	if strings.Join(got, ",") != "en-curso,despues-de-medianoche" {
		t.Fatalf("fiestas = %v", got)
	}

	// La cuenta regresiva sale con 4 h o menos, aunque la fiesta empiece después de medianoche.
	soonUser, soonID := uuid.NewString(), uuid.NewString()
	if _, err := db.ExecContext(ctx, `INSERT INTO events (id, title, date, location, slug)
		VALUES ($1, 'en-3h30', (NOW() AT TIME ZONE 'America/Montevideo') + INTERVAL '3 hours 30 minutes', 'x', 'en-3h30')`, soonID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO event_rsvps VALUES ($1, $2, 'going')`, soonUser, soonID); err != nil {
		t.Fatal(err)
	}
	if today, err := repo.GetTodayGoingEvent(ctx, soonUser); err != nil || today.ID != soonID {
		t.Fatalf("GetTodayGoingEvent a 3 h 30 del inicio: %+v %v", today, err)
	}
}
