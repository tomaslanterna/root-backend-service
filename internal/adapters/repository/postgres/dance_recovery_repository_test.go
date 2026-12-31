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
	"github.com/lib/pq"

	"root-backend-service/internal/core/ports"
)

// Opt-in: crea un esquema aleatorio con las tablas mínimas y lo borra al terminar.
//
//	DANCE_TEST_DATABASE_URL=postgres://... go test ./internal/adapters/repository/postgres -run TestDanceRecovery -v
func TestDanceRecoveryPostgresIntegration(t *testing.T) {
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
	schema := "dance_recovery_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	params := parsed.Query()
	params.Set("options", "-c search_path="+schema)
	parsed.RawQuery = params.Encode()
	db, err := sql.Open("postgres", parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Como en producción: `date` es la hora local de Montevideo sin zona y `end_date` guarda esa hora local como UTC.
	for _, stmt := range []string{
		`CREATE TABLE events (id UUID PRIMARY KEY, title TEXT, date TIMESTAMP NOT NULL, end_date TIMESTAMPTZ,
			latitude DOUBLE PRECISION, longitude DOUBLE PRECISION, geofence_radius_meters INTEGER)`,
		`CREATE TABLE event_rsvps (user_id UUID NOT NULL, event_id UUID NOT NULL, status TEXT NOT NULL, PRIMARY KEY (user_id, event_id))`,
		`CREATE TABLE event_attendance (user_id UUID NOT NULL, event_id UUID NOT NULL REFERENCES events(id),
			confirmed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(), source TEXT NOT NULL CHECK (source IN ('geofence','manual')),
			PRIMARY KEY (user_id, event_id))`,
		`CREATE TABLE dance_sessions (id UUID PRIMARY KEY, user_id UUID NOT NULL, event_id UUID NOT NULL REFERENCES events(id),
			steps_count INTEGER NOT NULL DEFAULT 0, start_time TIMESTAMPTZ, end_time TIMESTAMPTZ, is_validated BOOLEAN DEFAULT false,
			created_at TIMESTAMPTZ DEFAULT NOW(), UNIQUE (user_id, event_id))`,
		`CREATE TABLE dance_step_reports (id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY, user_id UUID NOT NULL, event_id UUID NOT NULL,
			window_from TIMESTAMPTZ NOT NULL, window_to TIMESTAMPTZ NOT NULL, total_steps INTEGER NOT NULL, health_steps INTEGER,
			sensor_steps INTEGER, steps_before INTEGER NOT NULL, steps_after INTEGER NOT NULL, platform TEXT,
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW())`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	const lat, lng = -34.9, -56.16
	// newEvent crea una fiesta que empezó hace `startedAgo` y termina dentro de `endsIn` (negativo: ya terminó).
	newEvent := func(startedAgo, endsIn time.Duration) string {
		t.Helper()
		id := uuid.NewString()
		if _, err := db.ExecContext(ctx, `INSERT INTO events (id, title, date, end_date, latitude, longitude, geofence_radius_meters)
			VALUES ($1, 'Fiesta', (NOW() - $2::interval) AT TIME ZONE 'America/Montevideo',
				((NOW() + $3::interval) AT TIME ZONE 'America/Montevideo') AT TIME ZONE 'UTC', $4, $5, 200)`,
			id, intervalArg(startedAgo), intervalArg(endsIn), lat, lng); err != nil {
			t.Fatal(err)
		}
		return id
	}
	going := func(userID, eventID string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `INSERT INTO event_rsvps VALUES ($1, $2, 'going')`, userID, eventID); err != nil {
			t.Fatal(err)
		}
	}
	repo := NewDanceRepository(db).(*danceRepository)
	now := time.Now()
	arrive := func(userID, eventID string, at time.Time, la, ln float64) error {
		_, err := repo.ReportArrival(ctx, userID, ports.ReportDanceArrivalRequest{EventID: eventID, Lat: la, Lng: ln, Accuracy: 20, ObservedAt: at})
		return err
	}

	t.Run("lectura sin conexión dentro de la geocerca", func(t *testing.T) {
		user, event := uuid.NewString(), newEvent(3*time.Hour, 3*time.Hour)
		going(user, event)
		observed := now.Add(-30 * time.Minute)
		arrival, err := repo.ReportArrival(ctx, user, ports.ReportDanceArrivalRequest{EventID: event, Lat: lat + 0.001, Lng: lng, Accuracy: 30, ObservedAt: observed})
		if err != nil {
			t.Fatal(err)
		}
		if d := arrival.ArrivedAt.Sub(observed); d > time.Second || d < -time.Second {
			t.Fatalf("arrivedAt = %v, want %v", arrival.ArrivedAt, observed)
		}
		if d := arrival.CountFrom.Sub(observed.Add(-ports.DanceArrivalLookback)); d > time.Second || d < -time.Second {
			t.Fatalf("countFrom = %v, want an hour before the arrival", arrival.CountFrom)
		}
		// Una lectura más temprana adelanta la llegada y el inicio de la sesión.
		earlier := now.Add(-2 * time.Hour)
		if err := arrive(user, event, earlier, lat, lng); err != nil {
			t.Fatal(err)
		}
		var confirmed, start time.Time
		if err := db.QueryRowContext(ctx, `SELECT a.confirmed_at, ds.start_time FROM event_attendance a
			JOIN dance_sessions ds USING (user_id, event_id) WHERE a.user_id = $1`, user).Scan(&confirmed, &start); err != nil {
			t.Fatal(err)
		}
		if d := confirmed.Sub(earlier); d > time.Second || d < -time.Second {
			t.Fatalf("confirmed_at = %v, want %v", confirmed, earlier)
		}
		if d := start.Sub(earlier.Add(-ports.DanceArrivalLookback)); d > time.Second || d < -time.Second {
			t.Fatalf("start_time = %v, want an hour before %v", start, earlier)
		}
		// Una más tardía no la atrasa.
		if err := arrive(user, event, now.Add(-10*time.Minute), lat, lng); err != nil {
			t.Fatal(err)
		}
		var again time.Time
		if err := db.QueryRowContext(ctx, `SELECT confirmed_at FROM event_attendance WHERE user_id = $1`, user).Scan(&again); err != nil {
			t.Fatal(err)
		}
		if !again.Equal(confirmed) {
			t.Fatalf("a later reading moved the arrival to %v", again)
		}
	})

	t.Run("lecturas rechazadas", func(t *testing.T) {
		user, event := uuid.NewString(), newEvent(time.Hour, 5*time.Hour)
		going(user, event)
		cases := map[string]error{
			"fuera de la geocerca": arrive(user, event, now, lat+0.01, lng),
			"antes del inicio":     arrive(user, event, now.Add(-2*time.Hour), lat, lng),
			"sin RSVP":             arrive(uuid.NewString(), event, now, lat, lng),
			"evento inexistente":   arrive(user, uuid.NewString(), now, lat, lng),
			"id que no es uuid":    arrive(user, "no-es-uuid", now, lat, lng),
		}
		for name, err := range cases {
			if !errors.Is(err, ports.ErrDanceArrivalRejected) {
				t.Errorf("%s: err = %v, want ErrDanceArrivalRejected", name, err)
			}
		}
		var n int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM event_attendance WHERE event_id = $1`, event).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("rejected readings created %d attendances", n)
		}
	})

	t.Run("puesta al día después de la fiesta", func(t *testing.T) {
		user := uuid.NewString()
		// Terminó hace 3 h: el sync en vivo ya cerró (fin + 2 h), se acepta la puesta al día.
		ended := newEvent(12*time.Hour, -3*time.Hour)
		// Terminó hace 1 h: el sync en vivo todavía suma deltas; un total ahora se contaría dos veces.
		recentlyEnded := newEvent(8*time.Hour, -time.Hour)
		ongoing := newEvent(time.Hour, 5*time.Hour)
		going(user, ended)
		going(user, recentlyEnded)
		going(user, ongoing)
		// La lectura sin conexión de hace 8 h llega recién ahora, con la fiesta terminada: igual cuenta.
		if err := arrive(user, ended, now.Add(-8*time.Hour), lat, lng); err != nil {
			t.Fatal(err)
		}
		if err := arrive(user, ongoing, now.Add(-10*time.Minute), lat, lng); err != nil {
			t.Fatal(err)
		}
		if err := arrive(user, recentlyEnded, now.Add(-5*time.Hour), lat, lng); err != nil {
			t.Fatal(err)
		}

		pending, err := repo.ListPendingCatchUps(ctx, user, ports.DanceCatchUpMaxAge)
		if err != nil {
			t.Fatal(err)
		}
		if len(pending) != 1 || pending[0].EventID != ended || pending[0].Title != "Fiesta" {
			t.Fatalf("pending = %+v, want only the event whose live sync already closed", pending)
		}
		if d := pending[0].EndsAt.Sub(now.Add(-3 * time.Hour)); d > time.Second || d < -time.Second {
			t.Fatalf("endsAt = %v, want three hours ago", pending[0].EndsAt)
		}

		catchUp := func(eventID string, total int, to *time.Time) (int, error) {
			return repo.CatchUpSteps(ctx, user, ports.DanceCatchUpRequest{EventID: eventID, TotalSteps: total, To: to}, ports.DanceCatchUpMaxAge)
		}
		// Todavía no (no es definitivo: 425 y la app reintenta): la fiesta sigue o el sync en vivo no cerró.
		if _, err := catchUp(ongoing, 1000, nil); !errors.Is(err, ports.ErrDanceCatchUpTooEarly) {
			t.Fatalf("ongoing event: err = %v, want ErrDanceCatchUpTooEarly", err)
		}
		if _, err := catchUp(recentlyEnded, 1000, nil); !errors.Is(err, ports.ErrDanceCatchUpTooEarly) {
			t.Fatalf("live sync still open: err = %v, want ErrDanceCatchUpTooEarly", err)
		}
		steps, err := catchUp(ended, 12000, nil)
		if err != nil || steps != 12000 {
			t.Fatalf("catch-up = %d, %v; want 12000", steps, err)
		}
		// Reintentar o mandar menos no suma ni baja.
		if steps, err := catchUp(ended, 12000, nil); err != nil || steps != 12000 {
			t.Fatalf("retry = %d, %v; want 12000", steps, err)
		}
		if steps, err := catchUp(ended, 500, nil); err != nil || steps != 12000 {
			t.Fatalf("smaller total = %d, %v; want 12000", steps, err)
		}
		// Tope por minuto hasta `to`: 10 minutos después del inicio de la fiesta (hace 12 h) son 2400 como mucho.
		start := now.Add(-12 * time.Hour)
		other := uuid.NewString()
		going(other, ended)
		if _, err := repo.ReportArrival(ctx, other, ports.ReportDanceArrivalRequest{EventID: ended, Lat: lat, Lng: lng, ObservedAt: now.Add(-8 * time.Hour)}); err != nil {
			t.Fatal(err)
		}
		to := start.Add(10 * time.Minute)
		capped, err := repo.CatchUpSteps(ctx, other, ports.DanceCatchUpRequest{EventID: ended, TotalSteps: 50000, To: &to}, ports.DanceCatchUpMaxAge)
		// El inicio del evento se guarda un instante después que `now`: puede faltar un segundo de los 10 minutos.
		if want := 10 * ports.MaxDanceStepsPerMinute; err != nil || capped > want || capped < want-20 {
			t.Fatalf("capped catch-up = %d, %v; want about %d", capped, err, want)
		}
		// Sin asistencia no hay puesta al día.
		stranger := uuid.NewString()
		if _, err := repo.CatchUpSteps(ctx, stranger, ports.DanceCatchUpRequest{EventID: ended, TotalSteps: 100}, ports.DanceCatchUpMaxAge); !errors.Is(err, ports.ErrDanceCatchUpNotAllowed) {
			t.Fatalf("no attendance: err = %v, want ErrDanceCatchUpNotAllowed", err)
		}
		// Vencida: la fiesta terminó hace más de maxAge.
		if _, err := catchUp(ended, 13000, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.CatchUpSteps(ctx, user, ports.DanceCatchUpRequest{EventID: ended, TotalSteps: 14000}, 30*time.Minute); !errors.Is(err, ports.ErrDanceCatchUpNotAllowed) {
			t.Fatalf("expired: err = %v, want ErrDanceCatchUpNotAllowed", err)
		}
	})

	near := func(got, want time.Time) bool { return got.Sub(want).Abs() < 2*time.Second }

	// Caso Solomun: abrió la app a mitad de la noche y root contaba recién desde una hora antes.
	t.Run("la puesta al día cuenta desde el inicio de la fiesta", func(t *testing.T) {
		user, event := uuid.NewString(), newEvent(12*time.Hour, -4*time.Hour)
		going(user, event)
		if err := arrive(user, event, now.Add(-6*time.Hour), lat, lng); err != nil {
			t.Fatal(err)
		}
		pending, err := repo.ListPendingCatchUps(ctx, user, ports.DanceCatchUpMaxAge)
		if err != nil || len(pending) != 1 {
			t.Fatalf("pending = %+v, %v", pending, err)
		}
		if !near(pending[0].CountFrom, now.Add(-12*time.Hour)) {
			t.Fatalf("countFrom = %v, want the start of the party", pending[0].CountFrom)
		}
		health, sensor, from := 19000, 15000, pending[0].CountFrom
		steps, err := repo.CatchUpSteps(ctx, user, ports.DanceCatchUpRequest{EventID: event, TotalSteps: 19000, From: &from,
			HealthSteps: &health, SensorSteps: &sensor, Platform: "ios"}, ports.DanceCatchUpMaxAge)
		if err != nil || steps != 19000 {
			t.Fatalf("catch-up = %d, %v; want 19000", steps, err)
		}
		// El inicio de la sesión no se mueve: los rankings de una crew lo comparan con cuándo entraste a ella.
		var start time.Time
		if err := db.QueryRowContext(ctx, `SELECT start_time FROM dance_sessions WHERE user_id = $1`, user).Scan(&start); err != nil || !near(start, now.Add(-7*time.Hour)) {
			t.Fatalf("start_time = %v, %v; want an hour before the arrival", start, err)
		}
		var total, h, s, before, after int
		var platform string
		if err := db.QueryRowContext(ctx, `SELECT total_steps, health_steps, sensor_steps, steps_before, steps_after, platform
			FROM dance_step_reports WHERE user_id = $1`, user).Scan(&total, &h, &s, &before, &after, &platform); err != nil {
			t.Fatal(err)
		}
		if total != 19000 || h != 19000 || s != 15000 || before != 0 || after != 19000 || platform != "ios" {
			t.Fatalf("report = %d %d %d %d %d %s", total, h, s, before, after, platform)
		}
		// Una app vieja no manda el detalle; y pasado el tope de lecturas los pasos se guardan igual.
		for i := 1; i <= ports.MaxDanceStepReportsPerParty+3; i++ {
			if steps, err := repo.CatchUpSteps(ctx, user, ports.DanceCatchUpRequest{EventID: event, TotalSteps: 19000 + i}, ports.DanceCatchUpMaxAge); err != nil || steps != 19000+i {
				t.Fatalf("catch-up %d = %d, %v", i, steps, err)
			}
		}
		var reports int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dance_step_reports WHERE user_id = $1`, user).Scan(&reports); err != nil || reports != ports.MaxDanceStepReportsPerParty {
			t.Fatalf("reports = %d, %v; want the cap %d", reports, err, ports.MaxDanceStepReportsPerParty)
		}
		if _, err := db.ExecContext(ctx, `UPDATE dance_step_reports SET created_at = NOW() - INTERVAL '91 days' WHERE platform = 'ios'`); err != nil {
			t.Fatal(err)
		}
		if err := repo.PruneStepReports(ctx, ports.DanceStepReportMaxAge); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dance_step_reports WHERE user_id = $1`, user).Scan(&reports); err != nil || reports != ports.MaxDanceStepReportsPerParty-1 {
			t.Fatalf("reports after prune = %d, %v", reports, err)
		}
	})

	t.Run("dos fiestas en la misma jornada no cuentan los mismos pasos desde el inicio", func(t *testing.T) {
		user := uuid.NewString()
		first, second := newEvent(14*time.Hour, -5*time.Hour), newEvent(13*time.Hour, -4*time.Hour)
		going(user, first)
		going(user, second)
		if err := arrive(user, first, now.Add(-13*time.Hour), lat, lng); err != nil {
			t.Fatal(err)
		}
		if err := arrive(user, second, now.Add(-8*time.Hour), lat, lng); err != nil {
			t.Fatal(err)
		}
		pending, err := repo.ListPendingCatchUps(ctx, user, ports.DanceCatchUpMaxAge)
		if err != nil || len(pending) != 2 || pending[0].EventID != second {
			t.Fatalf("pending = %+v, %v", pending, err)
		}
		if !near(pending[0].CountFrom, now.Add(-9*time.Hour)) || !near(pending[1].CountFrom, now.Add(-14*time.Hour)) {
			t.Fatalf("countFrom = %v and %v; want an hour before the second arrival and the start of the first party",
				pending[0].CountFrom, pending[1].CountFrom)
		}
	})

	t.Run("una asistencia cargada a mano después de la fiesta no tiene ventana", func(t *testing.T) {
		user, event := uuid.NewString(), newEvent(12*time.Hour, -4*time.Hour)
		if _, err := db.ExecContext(ctx, `INSERT INTO event_attendance (user_id, event_id, source) VALUES ($1, $2, 'manual')`, user, event); err != nil {
			t.Fatal(err)
		}
		if pending, err := repo.ListPendingCatchUps(ctx, user, ports.DanceCatchUpMaxAge); err != nil || len(pending) != 0 {
			t.Fatalf("pending = %+v, %v; want none", pending, err)
		}
	})

	t.Run("hasta 30 días después", func(t *testing.T) {
		const day = 24 * time.Hour
		user := uuid.NewString()
		recent, old := newEvent(20*day+8*time.Hour, -20*day), newEvent(31*day+8*time.Hour, -31*day)
		for event, at := range map[string]time.Time{recent: now.Add(-20*day - 4*time.Hour), old: now.Add(-31*day - 4*time.Hour)} {
			going(user, event)
			if err := arrive(user, event, at, lat, lng); err != nil {
				t.Fatal(err)
			}
		}
		pending, err := repo.ListPendingCatchUps(ctx, user, ports.DanceCatchUpMaxAge)
		if err != nil || len(pending) != 1 || pending[0].EventID != recent {
			t.Fatalf("pending = %+v, %v; want only the one from 20 days ago", pending, err)
		}
		if _, err := repo.CatchUpSteps(ctx, user, ports.DanceCatchUpRequest{EventID: old, TotalSteps: 100}, ports.DanceCatchUpMaxAge); !errors.Is(err, ports.ErrDanceCatchUpNotAllowed) {
			t.Fatalf("31 days: err = %v, want ErrDanceCatchUpNotAllowed", err)
		}
	})
}
