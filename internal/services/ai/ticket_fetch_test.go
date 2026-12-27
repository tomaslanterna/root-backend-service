package ai

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// El link de entradas lo puede cargar cualquiera (RRPP, CSV, eventos enviados): nunca se lee una dirección interna.
func TestFetchEventTicketsRefusesInternalAddresses(t *testing.T) {
	hits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		w.WriteHeader(http.StatusTeapot)
	}))
	defer server.Close()
	_, err := NewGeminiTicketProvider(nil).FetchEventTickets(context.Background(), "Fiesta", "2026-12-31", "Club", "UY", server.URL)
	if err == nil || hits != 0 || !strings.Contains(err.Error(), "no permitida") {
		t.Fatalf("leyó una dirección interna: %d pedidos, %v", hits, err)
	}
}
