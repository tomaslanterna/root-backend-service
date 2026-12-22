package postgres

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"root-backend-service/internal/core/domain"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type recordedSQL struct {
	mu      sync.Mutex
	queries []string
	execs   []string
}

func (s *recordedSQL) addQuery(query string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queries = append(s.queries, strings.Join(strings.Fields(query), " "))
}

func (s *recordedSQL) addExec(query string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.execs = append(s.execs, strings.Join(strings.Fields(query), " "))
}

type eventTestDriver struct{ state *recordedSQL }

func (d *eventTestDriver) Open(string) (driver.Conn, error) {
	return &eventTestConn{state: d.state}, nil
}

type eventTestConn struct{ state *recordedSQL }

func (c *eventTestConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepare is not supported by the test driver")
}
func (c *eventTestConn) Close() error              { return nil }
func (c *eventTestConn) Begin() (driver.Tx, error) { return eventTestTx{}, nil }
func (c *eventTestConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return eventTestTx{}, nil
}

func (c *eventTestConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	c.state.addExec(query)
	return driver.RowsAffected(1), nil
}

func (c *eventTestConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	c.state.addQuery(query)
	normalized := strings.Join(strings.Fields(query), " ")
	now := time.Date(2026, time.September, 20, 2, 0, 0, 0, time.UTC)

	switch {
	case strings.HasPrefix(normalized, "SELECT event_id::text, status FROM event_rsvps"):
		return newEventTestRows([]string{"event_id", "status"}, []driver.Value{"11111111-1111-1111-1111-111111111111", "going"}), nil
	case strings.Contains(normalized, "SELECT EXISTS(SELECT 1 FROM events"):
		return newEventTestRows([]string{"exists"}, []driver.Value{true}), nil
	case strings.HasPrefix(normalized, "SELECT TRIM(e.department) AS zone"):
		rows := newEventTestRows([]string{"zone", "total"}, []driver.Value{"Punta del Este", int64(67)})
		rows.values = append(rows.values, []driver.Value{"Montevideo", int64(16)})
		return rows, nil
	case strings.HasPrefix(normalized, "SELECT COUNT(*) FROM events e"):
		return newEventTestRows([]string{"count"}, []driver.Value{int64(3)}), nil
	case strings.HasPrefix(normalized, "SELECT COUNT(*) FROM event_rsvps r"):
		return newEventTestRows([]string{"count"}, []driver.Value{int64(1)}), nil
	case strings.HasPrefix(normalized, "SELECT COUNT(*) FROM comments"):
		return newEventTestRows([]string{"count"}, []driver.Value{int64(1)}), nil
	case strings.Contains(normalized, "COUNT(*) FILTER (WHERE status = 'going')") && strings.Contains(normalized, "WHERE event_id = $1::uuid"):
		return newEventTestRows([]string{"going", "not_going"}, []driver.Value{int64(8), int64(3)}), nil
	case strings.HasPrefix(normalized, "SELECT e.id, e.title") && strings.Contains(normalized, "e.geofence_radius_meters"):
		return newEventTestRows(
			[]string{"id", "title", "producer_id", "date", "end_date", "location", "latitude", "longitude", "banner", "description", "lineup", "genre", "price", "featured", "created_at", "going", "not_going", "user_rsvp", "ticket_tiers", "ticket_source", "ticket_url", "ticket_info_fetched_at", "geofence_radius_meters"},
			[]driver.Value{"event-1", "Fiesta", nil, now, nil, "Montevideo", float64(-34.8646274), float64(-56.0128957), "https://image", "Descripción", "{DJ}", "Electrónica", float64(1200), true, now, int64(8), int64(3), "going", []byte("[]"), nil, nil, nil, int64(1000)},
		), nil
	case strings.HasPrefix(normalized, "SELECT e.id, e.title"):
		return newEventTestRows(
			[]string{"id", "title", "producer_id", "date", "end_date", "location", "latitude", "longitude", "banner", "description", "lineup", "genre", "price", "featured", "created_at", "going", "not_going", "user_rsvp", "ticket_tiers", "ticket_source", "ticket_url", "ticket_info_fetched_at"},
			[]driver.Value{"event-1", "Fiesta", nil, now, nil, "Montevideo", nil, nil, "https://image", "Descripción", "{DJ}", "Electrónica", float64(1200), true, now, int64(8), int64(3), "going", []byte("[]"), nil, nil, nil},
		), nil
	case strings.HasPrefix(normalized, "SELECT u.id, u.name"):
		return newEventTestRows(
			[]string{"id", "name", "username", "avatar", "verified"},
			[]driver.Value{"followed-1", "Persona seguida", "seguida", nil, true},
		), nil
	case strings.HasPrefix(normalized, "SELECT c.id, c.target_id"):
		return newEventTestRows(
			[]string{"id", "target", "author", "name", "username", "avatar", "verified", "content", "timestamp"},
			[]driver.Value{"comment-1", "event-1", "user-1", "Usuario", "usuario", nil, true, "Comentario", now},
		), nil
	case strings.HasPrefix(normalized, "INSERT INTO comments"):
		return newEventTestRows([]string{"id", "timestamp"}, []driver.Value{"comment-new", now}), nil
	case strings.HasPrefix(normalized, "SELECT name, username, avatar_url, COALESCE(is_kyc_verified, false) FROM users"):
		return newEventTestRows([]string{"name", "username", "avatar", "verified"}, []driver.Value{"Usuario", "usuario", nil, false}), nil
	case strings.HasPrefix(normalized, "SELECT NULLIF(to_jsonb(e)->>'department','')"):
		return newEventTestRows([]string{"department", "country"}, []driver.Value{"Montevideo", "UY"}), nil
	default:
		return nil, fmt.Errorf("unexpected query: %s", normalized)
	}
}

type eventTestTx struct{}

func (eventTestTx) Commit() error   { return nil }
func (eventTestTx) Rollback() error { return nil }

type eventTestRows struct {
	columns []string
	values  [][]driver.Value
	index   int
}

func newEventTestRows(columns []string, row []driver.Value) *eventTestRows {
	return &eventTestRows{columns: columns, values: [][]driver.Value{row}}
}

func (r *eventTestRows) Columns() []string { return r.columns }
func (r *eventTestRows) Close() error      { return nil }
func (r *eventTestRows) Next(destination []driver.Value) error {
	if r.index >= len(r.values) {
		return io.EOF
	}
	copy(destination, r.values[r.index])
	r.index++
	return nil
}

var eventTestDriverID atomic.Int64

func newEventRepositoryForTest(t *testing.T) (*EventRepository, *recordedSQL) {
	t.Helper()
	state := &recordedSQL{}
	name := fmt.Sprintf("event-test-driver-%d", eventTestDriverID.Add(1))
	sql.Register(name, &eventTestDriver{state: state})
	db, err := sql.Open(name, "")
	if err != nil {
		t.Fatalf("opening test database: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return &EventRepository{db: db}, state
}

func TestBuildEventWhereCombinesFiltersAndAlwaysExcludesPastEvents(t *testing.T) {
	minPrice, maxPrice, paid := 100.0, 500.0, false
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 9, 30, 23, 59, 59, 0, time.UTC)
	where, args := buildEventWhere(domain.EventFilter{
		Genre: "Electrónica", Location: "Montevideo", MinPrice: &minPrice,
		MaxPrice: &maxPrice, IsFree: &paid, StartDate: &start, EndDate: &end, Query: "fiesta",
	}, 1)

	for _, expected := range []string{
		"COALESCE(e.end_date AT TIME ZONE 'UTC', e.date + INTERVAL '7 hours') >= (NOW() AT TIME ZONE 'America/Montevideo')", "e.genre ILIKE $1", "e.location ILIKE $2",
		"e.price >= $3", "e.price <= $4", "e.price > 0",
		"e.date >= $5", "e.date <= $6", "e.title ILIKE $7",
	} {
		if !strings.Contains(where, expected) {
			t.Fatalf("expected %q in where clause: %s", expected, where)
		}
	}
	if len(args) != 7 {
		t.Fatalf("expected 7 arguments, got %d", len(args))
	}
}

func TestBuildEventWhereFiltersByCountryAndExactZone(t *testing.T) {
	where, args := buildEventWhere(domain.EventFilter{Country: "AR", Zone: "Córdoba", Query: "techno"}, 2)
	for _, expected := range []string{
		// Sin país cargado cuenta como Uruguay.
		"COALESCE(NULLIF(UPPER(TRIM(e.country)), ''), 'UY') = $2", "TRIM(e.department) = $3", "e.title ILIKE $4",
	} {
		if !strings.Contains(where, expected) {
			t.Fatalf("expected %q in where clause: %s", expected, where)
		}
	}
	if len(args) != 3 || args[0] != "AR" || args[1] != "Córdoba" {
		t.Fatalf("unexpected arguments: %v", args)
	}
	if where, args := buildEventWhere(domain.EventFilter{Query: "techno"}, 1); strings.Contains(where, "e.country") || len(args) != 1 {
		t.Fatalf("sin país no se filtra por país (búsqueda global): %s %v", where, args)
	}
}

func TestGetFeaturedEventsFiltersByCountryInsteadOfText(t *testing.T) {
	repository, state := newEventRepositoryForTest(t)
	if _, err := repository.GetFeaturedEvents(context.Background(), "AR"); err != nil {
		t.Fatal(err)
	}
	queries := strings.Join(state.queries, "\n")
	if !strings.Contains(queries, "UPPER(TRIM(e.country))") || strings.Contains(queries, "e.location ILIKE") {
		t.Fatalf("featured must filter by country: %s", queries)
	}
}

func TestGetFeaturedEventsAlsoAsksForSponsored(t *testing.T) {
	repository, state := newEventRepositoryForTest(t)
	if _, err := repository.GetFeaturedEvents(context.Background(), "UY"); err != nil {
		t.Fatal(err)
	}
	queries := strings.Join(state.queries, "\n")
	if !strings.Contains(queries, "e.is_featured = $") || !strings.Contains(queries, "e.sponsored_position IS NOT NULL") {
		t.Fatalf("featured must also load the sponsored events: %s", queries)
	}
	if where, _ := buildEventWhere(domain.EventFilter{}, 1); strings.Contains(where, "sponsored_position") {
		t.Fatalf("the regular list does not filter by sponsorship: %s", where)
	}
}

func TestGetEventZonesGroupsUpcomingEventsOfTheCountry(t *testing.T) {
	repository, state := newEventRepositoryForTest(t)
	zones, err := repository.GetEventZones(context.Background(), "UY")
	if err != nil {
		t.Fatal(err)
	}
	if len(zones) != 2 || zones[0] != (domain.EventZone{Name: "Punta del Este", Count: 67}) || zones[1].Name != "Montevideo" {
		t.Fatalf("unexpected zones: %+v", zones)
	}
	query := strings.Join(state.queries, "\n")
	for _, expected := range []string{"e.date + INTERVAL '7 hours') >= (NOW()", "UPPER(TRIM(e.country))", "ORDER BY total DESC, zone ASC"} {
		if !strings.Contains(query, expected) {
			t.Fatalf("expected %q in %s", expected, query)
		}
	}
}

func TestGetEventsReturnsRealTotalAndStableFutureOrder(t *testing.T) {
	repository, state := newEventRepositoryForTest(t)
	events, total, err := repository.GetEvents(context.Background(), domain.EventFilter{Limit: 12}, "user-1")
	if err != nil {
		t.Fatalf("getting events: %v", err)
	}
	if total != 3 || len(events) != 1 || events[0].GoingCount != 8 || events[0].Price == nil {
		t.Fatalf("unexpected event result: total=%d events=%+v", total, events)
	}
	queries := strings.Join(state.queries, "\n")
	if !strings.Contains(queries, "ORDER BY e.date ASC, e.id ASC") {
		t.Fatalf("stable date order missing from query: %s", queries)
	}
}

func TestGetEventByIDPopulatesGeofenceRadiusMeters(t *testing.T) {
	repository, _ := newEventRepositoryForTest(t)
	ev, err := repository.GetEventByID(context.Background(), "event-1", "user-1")
	if err != nil {
		t.Fatalf("getting event by id: %v", err)
	}
	if ev.GeofenceRadiusMeters == nil || *ev.GeofenceRadiusMeters != 1000 {
		t.Fatalf("expected GeofenceRadiusMeters=1000, got %+v", ev.GeofenceRadiusMeters)
	}
}

func TestRSVPUsesUpsertAndReturnsUpdatedCounts(t *testing.T) {
	repository, state := newEventRepositoryForTest(t)
	going, notGoing, status, err := repository.RSVPEvent(context.Background(), "user-1", "event-1", "not_going")
	if err != nil {
		t.Fatalf("upserting rsvp: %v", err)
	}
	if going != 8 || notGoing != 3 || status != "not_going" {
		t.Fatalf("unexpected rsvp result: %d %d %s", going, notGoing, status)
	}
	execs := strings.Join(state.execs, "\n")
	if !strings.Contains(execs, "ON CONFLICT (user_id, event_id) DO UPDATE") {
		t.Fatalf("upsert clause missing: %s", execs)
	}
}

func TestFollowedAttendeesAreFilteredInSQL(t *testing.T) {
	repository, state := newEventRepositoryForTest(t)
	attendees, total, err := repository.GetFollowedGoingAttendees(context.Background(), "event-1", "user-1", 20, 0)
	if err != nil {
		t.Fatalf("getting followed attendees: %v", err)
	}
	if total != 1 || len(attendees) != 1 || attendees[0].ID != "followed-1" {
		t.Fatalf("unexpected attendees: total=%d data=%+v", total, attendees)
	}
	queries := strings.Join(state.queries, "\n")
	if !strings.Contains(queries, "JOIN users viewer") ||
		!strings.Contains(queries, "u.id::text = ANY(COALESCE(viewer.following") {
		t.Fatalf("follow restriction missing from SQL: %s", queries)
	}
	if strings.Contains(queries, "JOIN users current_user") {
		t.Fatalf("reserved current_user keyword must not be used as an alias: %s", queries)
	}
}

func TestEventCommentsArePaginatedNewestFirstAndCanBeCreated(t *testing.T) {
	repository, state := newEventRepositoryForTest(t)
	comments, total, err := repository.GetEventComments(context.Background(), "event-1", "", 20, 0)
	if err != nil {
		t.Fatalf("getting comments: %v", err)
	}
	if total != 1 || len(comments) != 1 || comments[0].Content != "Comentario" || !comments[0].IsVerified {
		t.Fatalf("unexpected comments: total=%d data=%+v", total, comments)
	}
	created, err := repository.CreateEventComment(context.Background(), "event-1", "user-1", "Nuevo")
	if err != nil {
		t.Fatalf("creating comment: %v", err)
	}
	if created.ID != "comment-new" || created.AuthorUsername != "usuario" {
		t.Fatalf("unexpected created comment: %+v", created)
	}
	queries := strings.Join(state.queries, "\n")
	if !strings.Contains(queries, "ORDER BY c.timestamp DESC, c.id DESC") {
		t.Fatalf("comment ordering missing: %s", queries)
	}
	if !strings.Contains(queries, "$1::uuid") || !strings.Contains(queries, "$2::uuid") {
		t.Fatalf("comment parameters must be cast consistently as UUIDs: %s", queries)
	}
}

func TestGetUserRSVPsReadsOnlyThePageWithTheUserIndex(t *testing.T) {
	repository, state := newEventRepositoryForTest(t)
	rsvps, err := repository.GetUserRSVPs(context.Background(), "22222222-2222-2222-2222-222222222222",
		[]string{"11111111-1111-1111-1111-111111111111", "not-a-uuid"})
	if err != nil {
		t.Fatalf("reading rsvps: %v", err)
	}
	if len(rsvps) != 1 || rsvps["11111111-1111-1111-1111-111111111111"] != "going" {
		t.Fatalf("unexpected rsvps: %v", rsvps)
	}
	queries := strings.Join(state.queries, "\n")
	if !strings.Contains(queries, "WHERE user_id = $1::uuid AND event_id = ANY($2::uuid[])") {
		t.Fatalf("query must filter by user and page ids: %s", queries)
	}
}

func TestGetUserRSVPsSkipsTheQueryWithoutAUserOrIDs(t *testing.T) {
	repository, state := newEventRepositoryForTest(t)
	for _, tc := range []struct {
		user string
		ids  []string
	}{{"", []string{"11111111-1111-1111-1111-111111111111"}}, {"22222222-2222-2222-2222-222222222222", nil}, {"22222222-2222-2222-2222-222222222222", []string{"x"}}} {
		rsvps, err := repository.GetUserRSVPs(context.Background(), tc.user, tc.ids)
		if err != nil || len(rsvps) != 0 {
			t.Fatalf("user %q ids %v: %v %v", tc.user, tc.ids, rsvps, err)
		}
	}
	if len(state.queries) != 0 {
		t.Fatalf("no query expected: %v", state.queries)
	}
}
