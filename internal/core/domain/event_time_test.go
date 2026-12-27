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
	end := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC) // end_date sí es un instante en UTC
	event.EndDate = &end
	if got := event.EndsAt(); !got.Equal(end) {
		t.Fatalf("EndsAt = %v, se esperaba %v", got.UTC(), end)
	}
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
