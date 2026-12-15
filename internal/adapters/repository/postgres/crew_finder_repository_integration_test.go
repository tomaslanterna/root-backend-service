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

// "Buscar a la crew". Opt-in, en un esquema aleatorio que se borra al terminar:
//
//	CREW_FINDER_TEST_DATABASE_URL=postgres://... go test ./internal/adapters/repository/postgres -run TestCrewFinderPostgres -v
func TestCrewFinderPostgresIntegration(t *testing.T) {
	dsn := os.Getenv("CREW_FINDER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set CREW_FINDER_TEST_DATABASE_URL to run the PostgreSQL integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := "crew_finder_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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

	migration, err := os.ReadFile("migrations/sql/00010_buscar_a_la_crew.sql")
	if err != nil {
		t.Fatal(err)
	}
	up := strings.SplitN(strings.SplitN(string(migration), "-- +goose Up", 2)[1], "-- +goose Down", 2)[0]
	for _, stmt := range []string{
		`CREATE TABLE users (id UUID PRIMARY KEY, name TEXT, username TEXT, avatar_url TEXT)`,
		`CREATE TABLE squads (id UUID PRIMARY KEY)`,
		`CREATE TABLE squad_members (squad_id UUID NOT NULL REFERENCES squads(id) ON DELETE CASCADE, user_id UUID NOT NULL REFERENCES users(id),
			PRIMARY KEY (squad_id, user_id))`,
		`CREATE TABLE user_blocks (blocker_id UUID NOT NULL, blocked_id UUID NOT NULL, PRIMARY KEY (blocker_id, blocked_id))`,
		up,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	crew, otherCrew := uuid.NewString(), uuid.NewString()
	me, ana, beto, caro, outsider := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	mustExec := func(q string, args ...interface{}) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for _, u := range []struct{ id, name string }{{me, "Mathi"}, {ana, "Ana"}, {beto, "Beto"}, {caro, "Caro"}, {outsider, "Otro"}} {
		mustExec(`INSERT INTO users (id, name, username, avatar_url) VALUES ($1, $2, LOWER($2), 'avatars/' || LOWER($2) || '.jpg')`, u.id, u.name)
	}
	mustExec(`INSERT INTO squads (id) VALUES ($1), ($2)`, crew, otherCrew)
	for _, u := range []string{me, ana, beto, caro} {
		mustExec(`INSERT INTO squad_members (squad_id, user_id) VALUES ($1, $2)`, crew, u)
	}
	mustExec(`INSERT INTO squad_members (squad_id, user_id) VALUES ($1, $2)`, otherCrew, outsider)
	// Caro bloqueó a Mathi: no se ven en ningún sentido.
	mustExec(`INSERT INTO user_blocks (blocker_id, blocked_id) VALUES ($1, $2)`, caro, me)

	repo := NewCrewFinderRepository(db)
	window := func() (time.Time, time.Time) {
		return time.Now().Add(-domain.CrewFinderLocationTTL), time.Now().Add(-domain.CrewFinderUWBTokenTTL)
	}

	// Fuera de la crew: 404 para todo.
	located, tokenAfter := window()
	if _, _, err := repo.FinderMembers(ctx, crew, outsider, located, tokenAfter); !errors.Is(err, domain.ErrCrewFinderNotMember) {
		t.Fatalf("outsider members: %v", err)
	}
	if err := repo.ShareFinder(ctx, crew, outsider, nil, nil); !errors.Is(err, domain.ErrCrewFinderNotMember) {
		t.Fatalf("outsider share: %v", err)
	}

	// Ana comparte con un token para mí y uno para alguien de otra crew (se ignora).
	anaFix := &domain.CrewFinderFix{Latitude: -34.9, Longitude: -56.16, Accuracy: 7, ObservedAt: time.Now().Add(-5 * time.Second)}
	if err := repo.ShareFinder(ctx, crew, ana, anaFix, []domain.CrewFinderToken{{ToUserID: me, Token: "YW5hLW1l"}, {ToUserID: outsider, Token: "bm8="}}); err != nil {
		t.Fatal(err)
	}
	var stray int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM crew_finder_uwb_tokens WHERE to_user = $1`, outsider).Scan(&stray); err != nil || stray != 0 {
		t.Fatalf("token for someone outside the crew was saved (%d, %v)", stray, err)
	}
	// Caro comparte: no la tengo que ver.
	if err := repo.ShareFinder(ctx, crew, caro, &domain.CrewFinderFix{Latitude: -34.91, Longitude: -56.17, Accuracy: 5, ObservedAt: time.Now()}, nil); err != nil {
		t.Fatal(err)
	}

	located, tokenAfter = window()
	members, sharing, err := repo.FinderMembers(ctx, crew, me, located, tokenAfter)
	if err != nil {
		t.Fatal(err)
	}
	if sharing {
		t.Fatal("I have not shared yet")
	}
	if len(members) != 2 {
		t.Fatalf("members = %+v (blocked users must not appear)", members)
	}
	if members[0].UserID != ana || members[0].Location == nil || members[0].UWBToken == nil || *members[0].UWBToken != "YW5hLW1l" {
		t.Fatalf("ana first, with location and my token: %+v", members[0])
	}
	if members[0].AvatarURL == nil || *members[0].AvatarURL != "avatars/ana.jpg" || members[0].Name != "Ana" {
		t.Fatalf("ana profile: %+v", members[0])
	}
	if members[1].UserID != beto || members[1].LastSeenAt != nil || members[1].Location != nil {
		t.Fatalf("beto is not sharing: %+v", members[1])
	}

	// Yo comparto sin GPS (adentro del boliche): cuento como compartiendo, sin ubicación.
	if err := repo.ShareFinder(ctx, crew, me, nil, []domain.CrewFinderToken{{ToUserID: ana, Token: "bWUtYW5h"}}); err != nil {
		t.Fatal(err)
	}
	if _, sharing, err = repo.FinderMembers(ctx, crew, me, located, tokenAfter); err != nil || !sharing {
		t.Fatalf("after sharing: %v %v", sharing, err)
	}
	anaView, _, err := repo.FinderMembers(ctx, crew, ana, located, tokenAfter)
	if err != nil {
		t.Fatal(err)
	}
	var mine *domain.CrewFinderMember
	for i := range anaView {
		if anaView[i].UserID == me {
			mine = &anaView[i]
		}
	}
	if mine == nil || mine.LastSeenAt == nil || mine.Location != nil || mine.UWBToken == nil {
		t.Fatalf("ana sees me sharing without a location and with my token: %+v", mine)
	}

	// Una lectura más vieja que la guardada no pisa la nueva.
	older := &domain.CrewFinderFix{Latitude: -30, Longitude: -50, Accuracy: 4, ObservedAt: anaFix.ObservedAt.Add(-time.Minute)}
	if err := repo.ShareFinder(ctx, crew, ana, older, nil); err != nil {
		t.Fatal(err)
	}
	members, _, _ = repo.FinderMembers(ctx, crew, me, located, tokenAfter)
	if members[0].Location.Latitude != -34.9 {
		t.Fatalf("an out of order fix overwrote the newer one: %+v", members[0].Location)
	}

	// Token vencido: no se entrega.
	mustExec(`UPDATE crew_finder_uwb_tokens SET updated_at = NOW() - INTERVAL '2 minutes' WHERE from_user = $1`, ana)
	members, _, _ = repo.FinderMembers(ctx, crew, me, located, time.Now().Add(-domain.CrewFinderUWBTokenTTL))
	if members[0].UWBToken != nil {
		t.Fatal("stale tokens must not be returned")
	}

	// Ubicación vencida: no se ve y el próximo envío de la crew la borra.
	mustExec(`INSERT INTO crew_finder_locations (squad_id, user_id, updated_at) VALUES ($1, $2, NOW() - INTERVAL '2 hours')
		ON CONFLICT (squad_id, user_id) DO UPDATE SET updated_at = EXCLUDED.updated_at`, crew, beto)
	if err := repo.ShareFinder(ctx, crew, me, nil, nil); err != nil {
		t.Fatal(err)
	}
	var betoRows int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM crew_finder_locations WHERE user_id = $1`, beto).Scan(&betoRows); err != nil || betoRows != 0 {
		t.Fatalf("expired rows are pruned (%d, %v)", betoRows, err)
	}

	// Avisos: sí a Ana, no a Caro (bloqueo) ni a alguien de otra crew; el nombre es el de quien busca.
	name, err := repo.PingTarget(ctx, crew, me, ana)
	if err != nil || name != "Mathi" {
		t.Fatalf("ping ana: %q %v", name, err)
	}
	if _, err := repo.PingTarget(ctx, crew, me, caro); !errors.Is(err, domain.ErrCrewFinderPeer) {
		t.Fatalf("ping blocked: %v", err)
	}
	if _, err := repo.PingTarget(ctx, crew, me, outsider); !errors.Is(err, domain.ErrCrewFinderPeer) {
		t.Fatalf("ping outsider: %v", err)
	}
	if _, err := repo.PingTarget(ctx, crew, outsider, ana); !errors.Is(err, domain.ErrCrewFinderNotMember) {
		t.Fatalf("ping from outside: %v", err)
	}

	// Dejar de compartir borra mi ubicación y los tokens en los dos sentidos.
	if err := repo.StopFinder(ctx, crew, me); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM crew_finder_locations WHERE user_id = $1)
		+ (SELECT COUNT(*) FROM crew_finder_uwb_tokens WHERE from_user = $1 OR to_user = $1)`, me).Scan(&left); err != nil || left != 0 {
		t.Fatalf("stop leaves %d rows (%v)", left, err)
	}

	// El CHECK de la tabla rechaza coordenadas imposibles aunque se saltee el servicio.
	if _, err := db.ExecContext(ctx, `INSERT INTO crew_finder_locations (squad_id, user_id, latitude, longitude, accuracy_m, located_at)
		VALUES ($1, $2, 120, 0, 5, NOW())`, crew, beto); err == nil {
		t.Fatal("impossible coordinates must be rejected")
	}
}
