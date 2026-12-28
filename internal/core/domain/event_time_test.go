package domain

import (
	"testing"
	"time"
)

// events.date es la hora de Montevideo escrita como UTC: 23:00 es "23:00Z", tres horas antes del inicio real. Los
// plazos de las transferencias la tomaban como un instante, así que la compra se cerraba 3 h antes de la fiesta.
func TestEventInstantsUseMontevideoTime(t *testing.T) {
	event := Event{Date: time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC)}
	start := time.Date(2027, 1, 1, 2, 0, 0, 0, time.UTC)
	if got := event.StartsAt(); !got.Equal(start) {
		t.Fatalf("StartsAt = %v, se esperaba %v", got.UTC(), start)
	}
	if got := event.EndsAt(); !got.Equal(start.Add(EventDefaultDuration)) {
		t.Fatalf("EndsAt sin fin = %v", got.UTC())
	}
	// end_date tiene la misma convención: las 06:00 de Montevideo guardadas como "06:00Z" (así lo escribe el importador
	// y así lo leen live-status, los avisos y las crews temporales).
	stored := time.Date(2027, 1, 1, 6, 0, 0, 0, time.UTC)
	end := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	event.EndDate = &stored
	if got := event.EndsAt(); !got.Equal(end) {
		t.Fatalf("EndsAt = %v, se esperaba %v", got.UTC(), end)
	}
	// La base devuelve end_date en la zona de la sesión: el resultado no puede depender de eso.
	local := stored.In(time.FixedZone("otra", -5*3600))
	event.EndDate = &local
	if got := event.EndsAt(); !got.Equal(end) {
		t.Fatalf("EndsAt desde otra zona = %v, se esperaba %v", got.UTC(), end)
	}
	// Un fin que no es posterior al inicio no vale: se usa la duración por defecto.
	early := time.Date(2026, 12, 31, 22, 0, 0, 0, time.UTC)
	event.EndDate = &early
	if got := event.EndsAt(); !got.Equal(start.Add(EventDefaultDuration)) {
		t.Fatalf("EndsAt con un fin anterior al inicio = %v", got.UTC())
	}
	event.EndDate = &stored
	before := start.Add(-time.Hour)
	if err := CheckReserveEvent(&event, before); err != nil {
		t.Fatalf("una hora antes de la fiesta todavía se puede comprar: %v", err)
	}
	if err := CheckReserveEvent(&event, start); err == nil {
		t.Fatal("ya empezó")
	}
	if _, err := CheckPublishEvent(&event, PublishTransferInput{}, before); PublishErrorCode(err) == PublishErrEventStarted {
		t.Fatal("una hora antes de la fiesta todavía se puede publicar")
	}
}
