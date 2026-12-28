package event

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Una ticketera caída (o la cuota de Gemini agotada) no se vuelve a consultar en cada visita al evento.
func TestTicketRefreshBacksOffAfterAnError(t *testing.T) {
	ai := &fakeTicketAI{calls: make(chan []string, 10), err: errors.New("ticket url respondió 503")}
	ev := newTestEvent()
	ev.TicketURL = ticketURL("https://tickets.example.com/fiesta")
	svc := NewEventService(&fakeEventRepo{event: ev, ticketCalls: make(chan ticketUpdate, 1)}, &fakeArtistRepo{}, ai, nil)
	for i := 0; i < 5; i++ {
		if _, err := svc.GetEventByID(context.Background(), "event-uuid", ""); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond) // deja terminar la búsqueda en segundo plano
	}
	if n := len(ai.calls); n != 1 {
		t.Fatalf("5 visitas hicieron %d búsquedas, se esperaba 1", n)
	}
}
