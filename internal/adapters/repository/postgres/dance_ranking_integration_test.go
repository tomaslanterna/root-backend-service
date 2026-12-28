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

// Opt-in: crea un esquema aleatorio con las tablas mínimas del ranking de pasos y lo borra al terminar.
// No toca datos reales.
//
//	DANCE_TEST_DATABASE_URL=postgres://... go test ./internal/adapters/repository/postgres -run TestDanceRanking -v
func openDanceRankingTestDB(t *testing.T) (*sql.DB, context.Context) {
	t.Helper()
	dsn := os.Getenv("DANCE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set DANCE_TEST_DATABASE_URL to run the PostgreSQL integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)

	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	schema := "dance_ranking_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+pq.QuoteIdentifier(schema)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(`DROP SCHEMA ` + pq.QuoteIdentifier(schema) + ` CASCADE`); err != nil {
			t.Errorf("isolated schema cleanup: %v", err)
		}
	})
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	params := parsed.Query()
	params.Set("options", "-c search_path="+schema+" -c TimeZone=UTC")
	parsed.RawQuery = params.Encode()
	db, err := sql.Open("postgres", parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	var actual string
	if err := db.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&actual); err != nil || actual != schema {
		t.Fatalf("refusing to run fixtures outside the isolated schema: %q (%v)", actual, err)
	}

	for _, stmt := range []string{
		`CREATE TABLE users (id UUID PRIMARY KEY, name TEXT NOT NULL, username TEXT NOT NULL, avatar_url TEXT,
			is_private BOOLEAN DEFAULT FALSE, suspended_at TIMESTAMPTZ, deleted_at TIMESTAMPTZ)`,
		`CREATE TABLE events (test_only BOOLEAN NOT NULL DEFAULT false, id UUID PRIMARY KEY, title TEXT NOT NULL DEFAULT 'fiesta', date TIMESTAMP NOT NULL DEFAULT NOW())`,
		`CREATE TABLE squads (id UUID PRIMARY KEY, event_id UUID REFERENCES events(id), name TEXT NOT NULL DEFAULT 'crew',
			type VARCHAR NOT NULL DEFAULT 'permanent', created_at TIMESTAMP DEFAULT NOW())`,
		`CREATE TABLE squad_members (squad_id UUID NOT NULL REFERENCES squads(id), user_id UUID NOT NULL REFERENCES users(id),
			role VARCHAR DEFAULT 'member', joined_at TIMESTAMP DEFAULT NOW(), PRIMARY KEY (squad_id, user_id))`,
		`CREATE TABLE dance_sessions (id UUID PRIMARY KEY DEFAULT gen_random_uuid(), user_id UUID NOT NULL REFERENCES users(id),
			event_id UUID NOT NULL REFERENCES events(id), steps_count INTEGER NOT NULL DEFAULT 0, start_time TIMESTAMPTZ,
			end_time TIMESTAMPTZ, is_validated BOOLEAN DEFAULT true, created_at TIMESTAMPTZ DEFAULT NOW(), UNIQUE (user_id, event_id))`,
		`CREATE TABLE event_attendance (user_id UUID NOT NULL REFERENCES users(id), event_id UUID NOT NULL REFERENCES events(id),
			confirmed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(), departed_at TIMESTAMPTZ, PRIMARY KEY (user_id, event_id))`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	return db, ctx
}

type danceFixtures struct {
	t   *testing.T
	db  *sql.DB
	ctx context.Context
}

func (f danceFixtures) exec(query string, args ...interface{}) {
	f.t.Helper()
	if _, err := f.db.ExecContext(f.ctx, query, args...); err != nil {
		f.t.Fatalf("%s: %v", query, err)
	}
}

func (f danceFixtures) user(name string) string {
	f.t.Helper()
	id := uuid.NewString()
	f.exec(`INSERT INTO users (id, name, username) VALUES ($1, $2, $3)`, id, name, strings.ToLower(name))
	return id
}

func (f danceFixtures) event() string {
	f.t.Helper()
	id := uuid.NewString()
	f.exec(`INSERT INTO events (id) VALUES ($1)`, id)
	return id
}

// session guarda una sesión con inicio y última sincronización relativos a ahora.
func (f danceFixtures) session(userID, eventID string, steps int, startedAgo, lastSyncAgo time.Duration) {
	f.t.Helper()
	f.exec(`INSERT INTO dance_sessions (user_id, event_id, steps_count, start_time, end_time, created_at)
		VALUES ($1, $2, $3, NOW() - $4 * INTERVAL '1 second', NOW() - $5 * INTERVAL '1 second', NOW() - $4 * INTERVAL '1 second')`,
		userID, eventID, steps, int(startedAgo.Seconds()), int(lastSyncAgo.Seconds()))
}

func rankingUserIDs(rows []map[string]interface{}) []string {
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, row["userId"].(string))
	}
	return out
}

func equalIDs(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestDanceRankingEventLiveRanking(t *testing.T) {
	db, ctx := openDanceRankingTestDB(t)
	f := danceFixtures{t: t, db: db, ctx: ctx}
	repo := NewDanceRepository(db)

	event := f.event()
	other := f.event()
	active := f.user("Activa")        // 500 pasos, sincronizó hace 5 minutos
	leader := f.user("Lider")         // 1000 pasos, última sincronización hace 2 horas y sin asistencia
	inVenue := f.user("EnLaPista")    // llegó (geofence) y sigue adentro, sin pasos
	left := f.user("SeFue")           // llegó y se fue, sin pasos
	elsewhere := f.user("OtraFiesta") // solo bailó en otra fiesta

	f.session(active, event, 500, time.Hour, 5*time.Minute)
	f.session(leader, event, 1000, 3*time.Hour, 2*time.Hour)
	f.session(elsewhere, other, 9999, time.Hour, time.Minute)
	f.exec(`INSERT INTO event_attendance (user_id, event_id, confirmed_at) VALUES ($1, $2, NOW() - INTERVAL '90 minutes')`, inVenue, event)
	f.exec(`INSERT INTO event_attendance (user_id, event_id, confirmed_at, departed_at) VALUES ($1, $2, NOW() - INTERVAL '80 minutes', NOW() - INTERVAL '10 minutes')`, left, event)

	result, err := repo.GetEventLiveRanking(ctx, event)
	if err != nil {
		t.Fatalf("GetEventLiveRanking: %v", err)
	}
	rows := result["data"].([]map[string]interface{})
	if got, want := rankingUserIDs(rows), []string{leader, active, inVenue, left}; !equalIDs(got, want) {
		t.Fatalf("orden del ranking = %v, se esperaba %v", got, want)
	}
	for i, row := range rows {
		if row["rank"] != i+1 {
			t.Fatalf("rank de la fila %d = %v", i, row["rank"])
		}
	}
	wantActive := map[string]bool{leader: false, active: true, inVenue: true, left: false}
	for _, row := range rows {
		if row["isActive"] != wantActive[row["userId"].(string)] {
			t.Fatalf("isActive de %s = %v", row["name"], row["isActive"])
		}
	}
	if result["totalDancers"] != 4 || result["activeDancers"] != 2 || result["totalEventSteps"] != 1500 {
		t.Fatalf("totales inesperados: %+v", result)
	}
}

func TestDanceRankingEventLiveRankingEdgeCases(t *testing.T) {
	db, ctx := openDanceRankingTestDB(t)
	f := danceFixtures{t: t, db: db, ctx: ctx}
	repo := NewDanceRepository(db)

	// Un id que no es UUID no llega a la base: respuesta vacía.
	result, err := repo.GetEventLiveRanking(ctx, "no-es-uuid")
	if err != nil || result["totalDancers"] != 0 || len(result["data"].([]map[string]interface{})) != 0 {
		t.Fatalf("id inválido: %+v, %v", result, err)
	}

	// Fiesta sin nadie.
	result, err = repo.GetEventLiveRanking(ctx, f.event())
	if err != nil || result["totalDancers"] != 0 || result["totalEventSteps"] != 0 {
		t.Fatalf("fiesta vacía: %+v, %v", result, err)
	}

	// Asistencia y pasos de la misma persona cuentan una sola vez.
	event := f.event()
	both := f.user("Ambas")
	f.exec(`INSERT INTO event_attendance (user_id, event_id, confirmed_at) VALUES ($1, $2, NOW() - INTERVAL '1 hour')`, both, event)
	f.session(both, event, 300, 50*time.Minute, time.Minute)
	result, err = repo.GetEventLiveRanking(ctx, event)
	if err != nil {
		t.Fatal(err)
	}
	if result["totalDancers"] != 1 || result["totalEventSteps"] != 300 || result["activeDancers"] != 1 {
		t.Fatalf("persona con asistencia y pasos duplicada: %+v", result)
	}
}

func TestDanceRankingPermanentCrewCountsOnlySessionsAfterJoining(t *testing.T) {
	db, ctx := openDanceRankingTestDB(t)
	f := danceFixtures{t: t, db: db, ctx: ctx}
	repo := NewDanceRepository(db)

	eventA := f.event()
	eventB := f.event()
	founder := f.user("Fundadora")
	newcomer := f.user("Nueva")
	quiet := f.user("Quieta")
	crew := uuid.NewString()
	f.exec(`INSERT INTO squads (id, type, created_at) VALUES ($1, 'permanent', NOW() AT TIME ZONE 'UTC' - INTERVAL '10 days')`, crew)
	f.exec(`INSERT INTO squad_members (squad_id, user_id, role, joined_at) VALUES
		($1, $2, 'host', NOW() AT TIME ZONE 'UTC' - INTERVAL '10 days'),
		($1, $3, 'member', NOW() AT TIME ZONE 'UTC' - INTERVAL '1 day'),
		($1, $4, 'member', NOW() AT TIME ZONE 'UTC' - INTERVAL '5 days')`, crew, founder, newcomer, quiet)

	// La fundadora bailó en las dos fiestas, ambas después de crear la crew.
	f.session(founder, eventA, 400, 3*24*time.Hour, 3*24*time.Hour-time.Hour)
	f.session(founder, eventB, 100, 2*time.Hour, time.Hour)
	// La nueva bailó 5000 pasos ANTES de unirse (no cuentan) y 300 después.
	f.session(newcomer, eventA, 5000, 3*24*time.Hour, 3*24*time.Hour-time.Hour)
	f.session(newcomer, eventB, 300, 2*time.Hour, time.Hour)

	allTime, err := repo.GetCrewLeaderboardAllTime(ctx, crew)
	if err != nil {
		t.Fatalf("GetCrewLeaderboardAllTime: %v", err)
	}
	if got, want := rankingUserIDs(allTime), []string{founder, newcomer, quiet}; !equalIDs(got, want) {
		t.Fatalf("orden histórico = %v, se esperaba %v", got, want)
	}
	wantSteps := map[string]int{founder: 500, newcomer: 300, quiet: 0}
	for _, row := range allTime {
		if row["steps"] != wantSteps[row["userId"].(string)] {
			t.Fatalf("pasos de %s = %v", row["name"], row["steps"])
		}
	}
	// Noches: A y B (los 5000 pasos de la nueva en A son de antes de unirse, pero la fundadora sí bailó ahí).
	if nights, err := repo.CountCrewNightsWithSteps(ctx, crew); err != nil || nights != 2 {
		t.Fatalf("noches con pasos = %d, %v; se esperaba 2", nights, err)
	}
	if allTime[0]["role"] != "host" {
		t.Fatalf("rol de la fundadora = %v", allTime[0]["role"])
	}

	byEvent, err := repo.GetCrewLeaderboardByEvent(ctx, crew, eventB)
	if err != nil {
		t.Fatalf("GetCrewLeaderboardByEvent: %v", err)
	}
	// En la fiesta B: la nueva (300) supera a la fundadora (100); la quieta queda con 0.
	if got, want := rankingUserIDs(byEvent), []string{newcomer, founder, quiet}; !equalIDs(got, want) {
		t.Fatalf("orden por fiesta = %v, se esperaba %v", got, want)
	}

	// Empate en pasos: desempata quien se unió antes.
	tied, err := repo.GetCrewLeaderboardByEvent(ctx, crew, f.event())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := rankingUserIDs(tied), []string{founder, quiet, newcomer}; !equalIDs(got, want) {
		t.Fatalf("desempate por antigüedad = %v, se esperaba %v", got, want)
	}
}

func TestDanceRankingTemporaryCrewCountsOnlyItsEvent(t *testing.T) {
	db, ctx := openDanceRankingTestDB(t)
	f := danceFixtures{t: t, db: db, ctx: ctx}
	repo := NewDanceRepository(db)

	crewEvent := f.event()
	otherEvent := f.event()
	host := f.user("Host")
	guest := f.user("Invitada")
	crew := uuid.NewString()
	f.exec(`INSERT INTO squads (id, event_id, type) VALUES ($1, $2, 'temporary')`, crew, crewEvent)
	// Se unieron hace poco, pero en una crew temporal no importa cuándo: cuenta toda la sesión de su fiesta.
	f.exec(`INSERT INTO squad_members (squad_id, user_id, role, joined_at) VALUES ($1, $2, 'host', NOW() AT TIME ZONE 'UTC'),
		($1, $3, 'member', NOW() AT TIME ZONE 'UTC')`, crew, host, guest)
	f.session(host, crewEvent, 200, 3*time.Hour, time.Minute)
	f.session(guest, crewEvent, 700, 3*time.Hour, time.Minute)
	f.session(host, otherEvent, 10000, 3*time.Hour, time.Minute)

	allTime, err := repo.GetCrewLeaderboardAllTime(ctx, crew)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := rankingUserIDs(allTime), []string{guest, host}; !equalIDs(got, want) {
		t.Fatalf("orden = %v, se esperaba %v", got, want)
	}
	if allTime[0]["steps"] != 700 || allTime[1]["steps"] != 200 {
		t.Fatalf("pasos inesperados: %+v", allTime)
	}
}

func TestDanceRankingInvalidIDsReturnEmpty(t *testing.T) {
	db, ctx := openDanceRankingTestDB(t)
	repo := NewDanceRepository(db)
	if rows, err := repo.GetCrewLeaderboardAllTime(ctx, "x"); err != nil || len(rows) != 0 {
		t.Fatalf("all time con id inválido: %v %v", rows, err)
	}
	if rows, err := repo.GetCrewLeaderboardByEvent(ctx, uuid.NewString(), "x"); err != nil || len(rows) != 0 {
		t.Fatalf("por fiesta con id inválido: %v %v", rows, err)
	}
}
