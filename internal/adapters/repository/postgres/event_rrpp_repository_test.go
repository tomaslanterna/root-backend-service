package postgres

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/joho/godotenv"
	"github.com/lib/pq"
	"root-backend-service/internal/core/domain"
)

// The migration may only create new objects: never alter, update or delete events or users.
func TestEventRRPPSchemaOnlyCreatesNewObjects(t *testing.T) {
	createOnly := regexp.MustCompile(`^CREATE (TABLE|INDEX) IF NOT EXISTS event_rrpps`)
	forbidden := regexp.MustCompile(`(?i)\b(ALTER|UPDATE|DELETE|DROP|TRUNCATE|INSERT)\b`)
	for _, stmt := range eventRRPPSchema {
		normalized := strings.Join(strings.Fields(stmt), " ")
		if !createOnly.MatchString(normalized) {
			t.Errorf("statement is not an idempotent CREATE of a new object: %s", normalized)
		}
		// ON DELETE CASCADE is a FK action, not a statement.
		if forbidden.MatchString(strings.ReplaceAll(normalized, "ON DELETE CASCADE", "")) {
			t.Errorf("statement must not modify existing data: %s", normalized)
		}
	}
}

// Opt-in: crea un esquema aleatorio con tablas mínimas de users/events y lo elimina al terminar.
// No toca usuarios ni eventos reales.
//
//	EVENT_RRPP_TEST_USE_LOCAL_ENV=1 go test ./internal/adapters/repository/postgres -run TestEventRRPPPostgresIntegration -v
//
// o definir EVENT_RRPP_TEST_DATABASE_URL con una base de pruebas.
func TestEventRRPPPostgresIntegration(t *testing.T) {
	dsn := os.Getenv("EVENT_RRPP_TEST_DATABASE_URL")
	if dsn == "" && os.Getenv("EVENT_RRPP_TEST_USE_LOCAL_ENV") == "1" {
		values, err := godotenv.Read("../../../../.env")
		if err != nil {
			t.Fatal(err)
		}
		dsn = values["DATABASE_URL"]
	}
	if dsn == "" {
		t.Skip("set EVENT_RRPP_TEST_DATABASE_URL (or EVENT_RRPP_TEST_USE_LOCAL_ENV=1) to run the PostgreSQL integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := "event_rrpp_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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

	mustExec := func(query string, args ...interface{}) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	mustExec(`CREATE TABLE users(id UUID PRIMARY KEY, email TEXT, password_hash TEXT, document_id TEXT, name TEXT,
 username TEXT UNIQUE, role VARCHAR(20), avatar_url TEXT, is_kyc_verified BOOLEAN DEFAULT FALSE, deleted_at TIMESTAMPTZ)`)
	mustExec(`CREATE TABLE events(id UUID PRIMARY KEY, title TEXT NOT NULL, date TIMESTAMP NOT NULL, lineup TEXT[],
 end_date TIMESTAMPTZ, slug TEXT, location TEXT, cinematic_banner_url TEXT, ticket_url TEXT, test_only BOOLEAN NOT NULL DEFAULT FALSE)`)

	newUser := func(name, role string, avatar *string) string {
		t.Helper()
		id := uuid.NewString()
		mustExec(`INSERT INTO users(id, email, password_hash, document_id, name, username, role, avatar_url, is_kyc_verified)
		 VALUES($1, $2, 'hash', 'DOC-123', $3, $4, $5, $6, TRUE)`, id, id+"@example.test", name, strings.ToLower(strings.ReplaceAll(name, " ", ""))+id[:4], role, avatar)
		return id
	}
	newEvent := func(title string) string {
		t.Helper()
		id := uuid.NewString()
		mustExec(`INSERT INTO events(id, title, date, lineup) VALUES($1, $2, NOW() + INTERVAL '2 days', ARRAY['DJ Uno'])`, id, title)
		return id
	}
	eventsSnapshot := func() string {
		t.Helper()
		var snapshot sql.NullString
		if err := db.QueryRowContext(ctx, `SELECT string_agg(to_jsonb(e)::text, '|' ORDER BY e.id) FROM events e`).Scan(&snapshot); err != nil {
			t.Fatal(err)
		}
		return snapshot.String
	}

	withRRPPs, withoutRRPPs := newEvent("Con RRPPs"), newEvent("Sin RRPPs")
	before := eventsSnapshot()

	repo := NewEventRRPPRepository(db)
	if err := repo.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := repo.InitSchema(ctx); err != nil {
		t.Fatalf("schema must be idempotent: %v", err)
	}
	if after := eventsSnapshot(); after != before {
		t.Fatalf("the migration must not touch existing events\nbefore: %s\nafter:  %s", before, after)
	}

	avatar := "avatars/x/1.jpg"
	empty := ""
	valentina := newUser("Valentina Sosa", "RRPP", &avatar)
	bruno := newUser("Bruno Diaz", "rrpp", &empty)
	ana := newUser("Ana Perez", "RRPP", nil)
	regular := newUser("Usuario Comun", "USER", nil)

	// Same position: ordered by name (Ana before Bruno). Valentina has a lower position.
	for _, a := range []struct {
		user     string
		position int
	}{{bruno, 2}, {valentina, 1}, {ana, 2}} {
		if err := repo.Assign(ctx, withRRPPs, a.user, a.position); err != nil {
			t.Fatalf("assign: %v", err)
		}
	}
	if err := repo.Assign(ctx, withRRPPs, regular, 0); !errors.Is(err, domain.ErrNotRRPP) {
		t.Fatalf("non-RRPP users cannot be assigned: %v", err)
	}
	if err := repo.Assign(ctx, withRRPPs, uuid.NewString(), 0); !errors.Is(err, domain.ErrUserNotFound) {
		t.Fatalf("missing user: %v", err)
	}
	if err := repo.Assign(ctx, uuid.NewString(), valentina, 0); !errors.Is(err, domain.ErrEventNotFound) {
		t.Fatalf("missing event: %v", err)
	}

	rrpps, err := repo.ListForEvent(ctx, withRRPPs)
	if err != nil {
		t.Fatal(err)
	}
	gotOrder := make([]string, len(rrpps))
	for i, r := range rrpps {
		gotOrder[i] = r.UserID
	}
	if want := []string{valentina, ana, bruno}; strings.Join(gotOrder, ",") != strings.Join(want, ",") {
		t.Fatalf("order must be position ASC then name: got %v want %v", gotOrder, want)
	}
	if rrpps[0].Name != "Valentina Sosa" || rrpps[0].Position != 1 || rrpps[0].AvatarURL == nil || *rrpps[0].AvatarURL != avatar {
		t.Fatalf("unexpected first rrpp: %+v", rrpps[0])
	}
	if rrpps[1].AvatarURL != nil || rrpps[2].AvatarURL != nil {
		t.Fatalf("missing or empty avatars must be null: %+v %+v", rrpps[1], rrpps[2])
	}

	none, err := repo.ListForEvent(ctx, withoutRRPPs)
	if err != nil || none == nil || len(none) != 0 {
		t.Fatalf("an event without rrpps returns an empty non-nil slice: %#v %v", none, err)
	}

	// Re-assigning only moves the position.
	if err := repo.Assign(ctx, withRRPPs, bruno, 0); err != nil {
		t.Fatal(err)
	}
	if rrpps, _ = repo.ListForEvent(ctx, withRRPPs); len(rrpps) != 3 || rrpps[0].UserID != bruno {
		t.Fatalf("upsert must update the position: %+v", rrpps)
	}

	// Losing the RRPP role hides the user without deleting the assignment.
	mustExec(`UPDATE users SET role = 'USER' WHERE id = $1`, ana)
	if rrpps, _ = repo.ListForEvent(ctx, withRRPPs); len(rrpps) != 2 {
		t.Fatalf("users without the RRPP role are not listed: %+v", rrpps)
	}

	if removed, err := repo.Remove(ctx, withRRPPs, valentina); err != nil || !removed {
		t.Fatalf("remove: %v %v", removed, err)
	}
	if removed, err := repo.Remove(ctx, withRRPPs, valentina); err != nil || removed {
		t.Fatalf("second remove must report nothing removed: %v %v", removed, err)
	}

	// Link de entradas propio (migración 00019).
	if err := repo.SetTicketURL(ctx, withRRPPs, bruno, strPtrTest("https://tickets.test/bruno")); err != nil {
		t.Fatal(err)
	}
	mustExec(`UPDATE users SET role = 'RRPP' WHERE id = $1`, ana)
	if rrpps, _ = repo.ListForEvent(ctx, withRRPPs); len(rrpps) != 2 || rrpps[0].UserID != bruno || rrpps[0].TicketURL == nil ||
		*rrpps[0].TicketURL != "https://tickets.test/bruno" || rrpps[1].TicketURL != nil {
		t.Fatalf("ticket url must be listed for its rrpp only: %+v", rrpps)
	}
	if err := repo.SetTicketURL(ctx, withoutRRPPs, bruno, strPtrTest("https://tickets.test/x")); !errors.Is(err, domain.ErrRRPPNotAssigned) {
		t.Fatalf("not assigned: %v", err)
	}
	if err := repo.SetTicketURL(ctx, withRRPPs, bruno, strPtrTest("javascript:alert(1)")); err == nil {
		t.Fatal("the CHECK constraint must reject non-https links")
	}
	if role, err := repo.ViewerRole(ctx, bruno); err != nil || role != "rrpp" {
		t.Fatalf("viewer role: %q %v", role, err)
	}
	if role, err := repo.ViewerRole(ctx, uuid.NewString()); err != nil || role != "" {
		t.Fatalf("missing viewer: %q %v", role, err)
	}

	// Mis eventos como RRPP: próximos y en curso, sin los terminados ni los de prueba.
	mustExec(`UPDATE events SET slug = 'con-rrpps', ticket_url = 'https://tickets.test/general', cinematic_banner_url = 'events/1.jpg' WHERE id = $1`, withRRPPs)
	past := newEvent("Pasado")
	mustExec(`UPDATE events SET date = NOW() - INTERVAL '3 days', end_date = NOW() - INTERVAL '2 days' WHERE id = $1`, past)
	hidden := newEvent("De prueba")
	mustExec(`UPDATE events SET test_only = TRUE WHERE id = $1`, hidden)
	ongoing := newEvent("En curso")
	mustExec(`UPDATE events SET date = NOW() - INTERVAL '30 hours', end_date = NOW() + INTERVAL '2 hours' WHERE id = $1`, ongoing)
	for _, id := range []string{past, hidden, ongoing} {
		if err := repo.Assign(ctx, id, bruno, 0); err != nil {
			t.Fatal(err)
		}
	}
	mine, err := repo.ListAssignedEvents(ctx, bruno, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(mine) != 2 || mine[0].EventID != ongoing || mine[1].EventID != withRRPPs {
		t.Fatalf("assigned events: %+v", mine)
	}
	if got := mine[1]; got.Slug != "con-rrpps" || got.FlyerURL != "events/1.jpg" || got.EventTicketURL == nil ||
		*got.EventTicketURL != "https://tickets.test/general" || got.TicketURL == nil || *got.TicketURL != "https://tickets.test/bruno" {
		t.Fatalf("assigned event fields: %+v", got)
	}
	if mine[0].TicketURL != nil || mine[0].EndDate == nil {
		t.Fatalf("ongoing event: %+v", mine[0])
	}
	if err := repo.SetTicketURL(ctx, withRRPPs, bruno, nil); err != nil {
		t.Fatal(err)
	}
	if mine, _ = repo.ListAssignedEvents(ctx, bruno, 10); mine[1].TicketURL != nil {
		t.Fatalf("clearing the link: %+v", mine[1])
	}
	// Listado de ADMIN: eventos próximos o en curso con RRPP oficiales vigentes, cada uno con sus RRPP y links.
	if err := repo.SetTicketURL(ctx, ongoing, bruno, strPtrTest("https://tickets.test/bruno-ongoing")); err != nil {
		t.Fatal(err)
	}
	all, err := repo.ListAllTicketLinks(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 || all[0].EventID != ongoing || all[1].EventID != withRRPPs {
		t.Fatalf("all ticket links events: %+v", all)
	}
	if len(all[0].RRPPs) != 1 || all[0].RRPPs[0].UserID != bruno || all[0].RRPPs[0].TicketURL == nil ||
		*all[0].RRPPs[0].TicketURL != "https://tickets.test/bruno-ongoing" {
		t.Fatalf("ongoing rrpps: %+v", all[0].RRPPs)
	}
	// withRRPPs: bruno (posición 0) y ana (2); valentina se quitó.
	if len(all[1].RRPPs) != 2 || all[1].RRPPs[0].UserID != bruno || all[1].RRPPs[1].UserID != ana || all[1].RRPPs[0].TicketURL != nil ||
		all[1].EventTicketURL == nil || all[1].FlyerURL != "events/1.jpg" {
		t.Fatalf("event with rrpps: %+v", all[1])
	}
	mustExec(`UPDATE users SET role = 'USER' WHERE id = $1`, bruno)
	if all, _ = repo.ListAllTicketLinks(ctx, 10); len(all) != 1 || all[0].EventID != withRRPPs || len(all[0].RRPPs) != 1 {
		t.Fatalf("events without a current RRPP are left out: %+v", all)
	}
	mustExec(`UPDATE users SET role = 'RRPP' WHERE id = $1`, bruno)

	if none, err := repo.ListAssignedEvents(ctx, regular, 10); err != nil || none == nil || len(none) != 0 {
		t.Fatalf("no assignments: %#v %v", none, err)
	}

	mustExec(`DELETE FROM events WHERE id = $1`, withRRPPs)
	var left int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM event_rrpps WHERE event_id = $1`, withRRPPs).Scan(&left); err != nil || left != 0 {
		t.Fatalf("deleting the event cascades to event_rrpps: %d %v", left, err)
	}
}

func strPtrTest(v string) *string { return &v }
