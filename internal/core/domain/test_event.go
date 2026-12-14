package domain

import (
	"errors"
	"time"
)

// Eventos de prueba ocultos (events.test_only): los crean los testers (event_testers, cargados a mano por SQL) para
// probar geocerca, live-status, pasos y puesta al día en cualquier lugar. No salen en ningún listado ni para los
// testers (ellos los ven en GET /v1/test-events) y por id solo los ven los testers.
const (
	TestEventTitleMax           = 80
	TestEventLocationMax        = 120
	TestEventDefaultLocation    = "Evento de prueba"
	TestEventDescription        = "Evento de prueba: solo lo ven los testers."
	TestEventMinRadiusMeters    = 50
	TestEventMaxRadiusMeters    = 1000
	TestEventDefaultRadius      = 150
	TestEventMaxDuration        = 24 * time.Hour
	TestEventListLimit          = 50
	TestEventListKeepAfterEnded = 7 * 24 * time.Hour
)

// ErrNotEventTester: quien pide no está en event_testers (403).
var ErrNotEventTester = errors.New("not an event tester")

// NewTestEvent es un evento de prueba ya validado. StartsAt y EndsAt son la hora local de Montevideo en forma UTC
// (la misma convención que events.date): 21:00 de Montevideo es 21:00 UTC acá.
type NewTestEvent struct {
	Title                string
	StartsAt             time.Time
	EndsAt               time.Time
	Latitude             float64
	Longitude            float64
	GeofenceRadiusMeters int
	Location             string
}
