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

	"github.com/google/uuid"
	"github.com/joho/godotenv"
	"github.com/lib/pq"
)

// Opt-in, como la de afters: crea un esquema aleatorio y lo elimina al terminar.
//
//	AFTERS_TEST_USE_LOCAL_ENV=1 go test ./internal/adapters/repository/postgres -run TestEventGeofencePostgresIntegration -v
func TestEventGeofencePostgresIntegration(t *testing.T) {
	dsn := os.Getenv("AFTERS_TEST_DATABASE_URL")
	if dsn == "" && os.Getenv("AFTERS_TEST_USE_LOCAL_ENV") == "1" {
		values, err := godotenv.Read("../../../../.env")
		if err != nil {
			t.Fatal(err)
		}
		dsn = values["DATABASE_URL"]
	}
	if dsn == "" {
		t.Skip("set AFTERS_TEST_DATABASE_URL (or AFTERS_TEST_USE_LOCAL_ENV=1) to run the PostgreSQL integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := "event_geofence_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+pq.QuoteIdentifier(schema)); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := admin.Exec(`DROP SCHEMA ` + pq.QuoteIdentifier(schema) + ` CASCADE`); err != nil {
			t.Errorf("isolated schema cleanup: %v", err)
		}
	}()
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	parsed.Host = strings.Replace(parsed.Host, "-pooler.", ".", 1)
	params := parsed.Query()
	params.Set("options", "-c search_path="+schema)
	parsed.RawQuery = params.Encode()
	db, err := sql.Open("postgres", parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var actual string
	if err := db.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&actual); err != nil || actual != schema {
		t.Fatalf("refusing to run fixtures outside the isolated schema: %q (%v)", actual, err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE events(id UUID PRIMARY KEY, title TEXT NOT NULL, date TIMESTAMP NOT NULL,
		latitude DOUBLE PRECISION, longitude DOUBLE PRECISION, geofence_radius_meters INTEGER)`); err != nil {
		t.Fatal(err)
	}
	withRadius, withoutLocation := uuid.NewString(), uuid.NewString()
	if _, err := db.ExecContext(ctx, `INSERT INTO events(id, title, date, latitude, longitude, geofence_radius_meters) VALUES
		($1, 'Con radio', NOW(), -34.9, -56.2, 450), ($2, 'Sin ubicación', NOW(), NULL, NULL, NULL)`, withRadius, withoutLocation); err != nil {
		t.Fatal(err)
	}

	repo := NewEventRepository(db).(*EventRepository)
	event, err := repo.GetEventGeofence(ctx, strings.ToUpper(withRadius))
	if err != nil {
		t.Fatal(err)
	}
	if event.ID != withRadius || event.Latitude == nil || *event.Latitude != -34.9 || event.Longitude == nil || *event.Longitude != -56.2 ||
		event.GeofenceRadiusMeters == nil || *event.GeofenceRadiusMeters != 450 {
		t.Fatalf("unexpected geofence: %+v", event)
	}
	event, err = repo.GetEventGeofence(ctx, withoutLocation)
	if err != nil {
		t.Fatal(err)
	}
	if event.Latitude != nil || event.Longitude != nil || event.GeofenceRadiusMeters != nil {
		t.Fatalf("expected NULL location to stay nil: %+v", event)
	}
	for _, missing := range []string{uuid.NewString(), "danzeria-presenta-greggio", ""} {
		if _, err := repo.GetEventGeofence(ctx, missing); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("GetEventGeofence(%q) = %v, want sql.ErrNoRows", missing, err)
		}
	}
}
