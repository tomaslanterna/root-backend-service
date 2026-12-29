package postgres_test

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"root-backend-service/internal/services/eventimport"
)

type venueEvent struct {
	Location, Department, City string
	Lat, Lng                   float64
	Radius                     int
	Venue                      string
}

func (d *fullDB) venueEvent(id string) venueEvent {
	d.t.Helper()
	var e venueEvent
	if err := d.QueryRowContext(d.ctx, `SELECT location, COALESCE(department, ''), COALESCE(city, ''), COALESCE(latitude, 0)::float8,
		COALESCE(longitude, 0)::float8, COALESCE(geofence_radius_meters, 0), COALESCE(venue_id::text, '') FROM events WHERE id = $1::uuid`, id).
		Scan(&e.Location, &e.Department, &e.City, &e.Lat, &e.Lng, &e.Radius, &e.Venue); err != nil {
		d.t.Fatal(err)
	}
	return e
}

func (d *fullDB) scalar(query string, args ...interface{}) string {
	d.t.Helper()
	var s string
	if err := d.QueryRowContext(d.ctx, query, args...).Scan(&s); err != nil {
		d.t.Fatalf("%s: %v", query, err)
	}
	return s
}

// addEvent crea un evento que empieza dentro de `in` (hora de Montevideo) como lo haría cualquier camino de alta.
func (d *fullDB) addEvent(location, department, in string, lat, lng float64) string {
	d.t.Helper()
	return d.scalar(`INSERT INTO events (title, location, department, country, date, latitude, longitude)
		VALUES ('Fiesta', $1, NULLIF($2, ''), 'UY', (NOW() AT TIME ZONE 'America/Montevideo') + $3::interval, NULLIF($4::float8, 0), NULLIF($5::float8, 0))
		RETURNING id::text`, location, department, in, lat, lng)
}

const (
	ciprianiLat, ciprianiLng = -34.9429949, -54.9168433
	wrongLat, wrongLng       = -34.9311, -54.9203
)

// SECURITY_TEST_DATABASE_URL=postgres://... go test ./internal/adapters/repository/postgres -run TestVenues -v
func TestVenuesFillEvents(t *testing.T) {
	db := openFullSchema(t)
	cipriani := db.scalar(`SELECT id::text FROM venues WHERE name = 'Cipriani'`)

	t.Run("un evento nuevo toma los datos del lugar verificado", func(t *testing.T) {
		got := db.venueEvent(db.addEvent(" CIPRIANI ", "Maldonado", "1 day", wrongLat, wrongLng))
		if got != (venueEvent{"Cipriani", "Punta del Este", "Punta del Este", ciprianiLat, ciprianiLng, 700, cipriani}) {
			t.Fatalf("%+v", got)
		}
		// También sin punto ni zona (así entra "Mandanos tu evento").
		if got := db.venueEvent(db.addEvent("Cipriani", "", "1 day", 0, 0)); got.Lat != ciprianiLat || got.Venue != cipriani {
			t.Fatalf("%+v", got)
		}
	})

	t.Run("el mismo nombre en otra zona o país es otro lugar", func(t *testing.T) {
		if got := db.venueEvent(db.addEvent("Cipriani", "Montevideo", "1 day", -34.9, -56.1)); got.Venue != "" || got.Lat != -34.9 {
			t.Fatalf("%+v", got)
		}
		id := db.scalar(`INSERT INTO events (title, location, country, date) VALUES ('x', 'Cipriani', 'AR', NOW()) RETURNING id::text`)
		if got := db.venueEvent(id); got.Venue == cipriani || got.Lat != 0 {
			t.Fatalf("%+v", got)
		}
	})

	t.Run("un lugar nuevo queda sin verificar y no cambia el evento", func(t *testing.T) {
		first := db.venueEvent(db.addEvent("Parador Ñandú", "Punta del Este", "1 day", -34.95, -54.95))
		second := db.venueEvent(db.addEvent("PARADOR NANDU", "", "2 days", -34.80, -54.80))
		if first.Venue == "" || first.Venue != second.Venue || second.Location != "PARADOR NANDU" || second.Lat != -34.80 {
			t.Fatalf("%+v %+v", first, second)
		}
		if n := db.count(`SELECT COUNT(*) FROM venues WHERE id = $1::uuid AND verified_at IS NULL AND latitude = -34.95`, first.Venue); n != 1 {
			t.Fatal("debería existir sin verificar, con el punto del primer evento")
		}
	})

	t.Run("lo que no es un lugar no crea ninguno", func(t *testing.T) {
		before := db.count(`SELECT COUNT(*) FROM venues`)
		for _, name := range []string{"TBC", "SECRET TO BE CONFIRMED", "Lugar a confirmar", "La Barra", "Punta del Este", "MANANTIALES", " - "} {
			if got := db.venueEvent(db.addEvent(name, "Punta del Este", "1 day", 0, 0)); got.Venue != "" {
				t.Errorf("%q: %+v", name, got)
			}
		}
		if after := db.count(`SELECT COUNT(*) FROM venues`); after != before {
			t.Errorf("lugares: %d → %d", before, after)
		}
	})

	t.Run("un evento de prueba no participa", func(t *testing.T) {
		before := db.count(`SELECT COUNT(*) FROM venues`)
		for _, name := range []string{"Cipriani", "Casa de Tomi"} {
			id := db.scalar(`INSERT INTO events (title, location, date, latitude, longitude, test_only) VALUES ('x', $1, NOW(), -34.1, -56.1, TRUE) RETURNING id::text`, name)
			if got := db.venueEvent(id); got.Venue != "" || got.Lat != -34.1 {
				t.Errorf("%+v", got)
			}
		}
		if after := db.count(`SELECT COUNT(*) FROM venues`); after != before {
			t.Errorf("lugares: %d → %d", before, after)
		}
	})

	t.Run("un punto imposible no frena el alta", func(t *testing.T) {
		if got := db.venueEvent(db.addEvent("Lugar Roto", "", "1 day", 95, -54)); got.Venue == "" || got.Lat != 95 {
			t.Fatalf("%+v", got)
		}
	})
}

func TestVenuesUpdateEvents(t *testing.T) {
	db := openFullSchema(t)
	past := db.addEvent("Narbona", "Punta del Este", "-3 days", -34.1, -54.1)
	live := db.addEvent("Narbona", "Punta del Este", "-6 hours", -34.2, -54.2)
	next := db.addEvent("NARBONA", "Punta del Este", "3 days", -34.3, -54.3)
	big := db.addEvent("Narbona", "Punta del Este", "3 days", -34.4, -54.4)
	db.exec(`UPDATE events SET geofence_radius_meters = 2000 WHERE id = $1::uuid`, big)
	venue := db.venueEvent(next).Venue

	// Corregir un lugar sin verificar no toca eventos; verificarlo sí, menos los pasados.
	db.exec(`UPDATE venues SET latitude = -34.87, longitude = -54.84, geofence_radius_meters = 400 WHERE id = $1::uuid`, venue)
	if got := db.venueEvent(next); got.Lat != -34.3 {
		t.Fatalf("sin verificar: %+v", got)
	}
	db.exec(`UPDATE venues SET verified_at = NOW() WHERE id = $1::uuid`, venue)
	for id, radius := range map[string]int{live: 400, next: 400, big: 2000} {
		if got := db.venueEvent(id); got.Location != "Narbona" || got.Lat != -34.87 || got.Lng != -54.84 || got.Radius != radius {
			t.Errorf("verificado: %+v, radio esperado %d", got, radius)
		}
	}

	// Corregir uno verificado cambia cada dato solo donde seguía el anterior.
	db.exec(`UPDATE events SET latitude = -34.5 WHERE id = $1::uuid`, big)
	db.exec(`UPDATE venues SET name = 'Narbona Wine Lodge', latitude = -34.88, geofence_radius_meters = 500 WHERE id = $1::uuid`, venue)
	if got := db.venueEvent(next); got.Location != "Narbona Wine Lodge" || got.Lat != -34.88 || got.Radius != 500 {
		t.Errorf("corregido: %+v", got)
	}
	if got := db.venueEvent(big); got.Location != "Narbona Wine Lodge" || got.Lat != -34.5 || got.Radius != 2000 {
		t.Errorf("cambiado a mano: %+v", got)
	}
	if got := db.venueEvent(past); got.Location != "Narbona" || got.Lat != -34.1 || got.Radius != 700 || got.Venue != venue {
		t.Errorf("pasado: %+v", got)
	}
	// El nombre anterior sigue sirviendo.
	if got := db.venueEvent(db.addEvent("narbona", "", "1 day", 0, 0)); got.Venue != venue || got.Lat != -34.88 {
		t.Errorf("nombre anterior: %+v", got)
	}

	// Dos nombres del mismo lugar se unen.
	other := db.venueEvent(db.addEvent("Bodega Narbona", "", "1 day", -34.0, -54.0)).Venue
	if n := db.scalar(`SELECT root_merge_venues($1::uuid, $2::uuid)::text`, other, venue); n != "1" {
		t.Errorf("unidos: %s", n)
	}
	if got := db.venueEvent(db.addEvent("BODEGA NARBONA", "", "1 day", 0, 0)); got.Venue != venue {
		t.Errorf("alias unido: %+v", got)
	}
	if n := db.count(`SELECT COUNT(*) FROM events WHERE venue_id = $1::uuid AND latitude = -34.0`, venue); n != 0 {
		t.Error("el evento unido debería tomar el punto verificado")
	}
	if n := db.count(`SELECT COUNT(*) FROM venues WHERE id = $1::uuid`, other); n != 0 {
		t.Error("el lugar unido debería borrarse")
	}

	// Un alias no puede ser de dos lugares, y verificar exige un punto.
	for _, query := range []string{
		`INSERT INTO venues (name, country) VALUES ('NARBONA', 'UY')`,
		`INSERT INTO venues (name, country, verified_at) VALUES ('Sin punto', 'UY', NOW())`,
		`INSERT INTO venues (name, country, latitude) VALUES ('Medio punto', 'UY', -34)`,
	} {
		if _, err := db.ExecContext(db.ctx, query); err == nil {
			t.Errorf("debería fallar: %s", query)
		}
	}
}

// Los eventos que ya estaban (sin venue_id) quedan unidos al cargar su lugar o un alias.
func TestVenuesLinkExistingEvents(t *testing.T) {
	db := openFullSchema(t)
	old := db.addEvent("Medellin POLO CLUB", "Punta del Este", "1 day", -34.8167, -54.6333)
	alias := db.addEvent("La Pista - Medellín Polo Club", "Punta del Este", "1 day", -34.85, -54.73)
	db.exec(`UPDATE events SET venue_id = NULL`)
	db.exec(`DELETE FROM venues`)
	venue := db.scalar(`INSERT INTO venues (name, country, department, latitude, longitude, verified_at)
		VALUES ('Medellín Polo Club', 'UY', 'Punta del Este', -34.85, -54.73, NOW()) RETURNING id::text`)
	if got := db.venueEvent(old); got.Venue != venue || got.Lat != -34.85 || got.Location != "Medellín Polo Club" {
		t.Fatalf("%+v", got)
	}
	if got := db.venueEvent(alias); got.Venue != "" {
		t.Fatalf("todavía no es alias: %+v", got)
	}
	db.exec(`INSERT INTO venue_aliases (venue_id, alias) VALUES ($1::uuid, 'La Pista - Medellín Polo Club')`, venue)
	if got := db.venueEvent(alias); got.Venue != venue || got.Location != "Medellín Polo Club" {
		t.Fatalf("%+v", got)
	}
}

func TestVenuesImporterStore(t *testing.T) {
	db := openFullSchema(t)
	db.addEvent("Parador", "Punta del Este", "1 day", -34.95, -54.95)
	store := &eventimport.SQLStore{DB: db.DB}
	venues, err := store.Venues(db.ctx)
	if err != nil {
		t.Fatal(err)
	}
	known, ok := venues["UY|cipriani"]
	if !ok || known.ID == "" || known.Lat != ciprianiLat || known.Department != "Punta del Este" {
		t.Fatalf("verificado: %+v", known)
	}
	if v := venues["UY|parador"]; v.ID != "" || v.Lat != -34.95 {
		t.Fatalf("de otro evento: %+v", v)
	}
	id, err := store.Insert(db.ctx, eventimport.NewEvent{
		Event:    eventimport.Event{Title: "ANOTR", VenueName: "Cipriani (Sunset)", Country: "UY", StartsAt: time.Now().AddDate(0, 0, 2)},
		Place:    eventimport.Place{Lat: known.Lat, Lng: known.Lng, City: known.City, Department: known.Department, VenueID: known.ID},
		HasPlace: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := db.venueEvent(id); got.Venue != known.ID || got.Location != "Cipriani" || got.Lat != ciprianiLat {
		t.Fatalf("%+v", got)
	}
}

// La clave de SQL y la del importador tienen que dar lo mismo, y el fin por defecto, el del resto del backend.
func TestVenuesFunctions(t *testing.T) {
	db := openFullSchema(t)
	for in, want := range map[string]string{
		"L`Club": "l club", "M2 [Punta del Este]": "m2 punta del este", "  Ñandú — Terraza ": "nandu terraza", "": "",
	} {
		if got := db.scalar(`SELECT root_venue_key($1)`, in); got != want {
			t.Errorf("%q: %q, se esperaba %q", in, got, want)
		}
	}
	var open, closed sql.NullBool
	if err := db.QueryRowContext(db.ctx, strings.ReplaceAll(`SELECT root_event_not_over(NOW_UY - INTERVAL '6 hours 59 minutes', NULL),
		root_event_not_over(NOW_UY - INTERVAL '7 hours 1 minute', NULL)`, "NOW_UY", "(NOW() AT TIME ZONE 'America/Montevideo')::timestamp")).Scan(&open, &closed); err != nil {
		t.Fatal(err)
	}
	if !open.Bool || closed.Bool {
		t.Errorf("fin por defecto: %v %v", open, closed)
	}
}
