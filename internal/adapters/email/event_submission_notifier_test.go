package email

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
)

func TestSendEventSubmissionNotification(t *testing.T) {
	sender, err := NewTransactional("resend", "test-key", "Root <root@example.com>")
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		To                  []string
		Subject, Text, HTML string
	}
	var key string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key = r.Header.Get("Idempotency-Key")
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		w.Write([]byte(`{"id":"receipt"}`))
	}))
	defer server.Close()
	sender.endpoint = server.URL
	notifier, err := NewReportNotifier(sender, "soporte@example.com")
	if err != nil {
		t.Fatal(err)
	}
	notifier.SetPanelURL("https://root.example.com/")
	submission := domain.AdminEventSubmission{
		EventSubmission: domain.EventSubmission{ID: "s1", Name: "Fiesta\r\n<b>X</b>", VenueName: "Club", VenueAddress: "Calle 1",
			StartsAt: time.Date(2026, 12, 31, 2, 30, 0, 0, time.UTC), SubmitterRole: domain.SubmitterOrganizer},
		Contact:   "ana@example.com",
		Submitter: domain.AfterPerson{Name: "Ana", Username: "ana"},
	}
	if err := notifier.SendEventSubmissionNotification(context.Background(), submission); err != nil {
		t.Fatal(err)
	}
	if key != "event-submission-s1" || len(body.To) != 1 || body.To[0] != "soporte@example.com" || body.Subject != "Evento para revisar: Fiesta <b>X</b>" {
		t.Fatalf("unexpected envelope: %q %+v", key, body)
	}
	// 02:30 UTC es la noche anterior en Montevideo.
	for _, want := range []string{"30/12/2026 23:30", "ana@example.com", "@ana", "Organiza el evento", "https://root.example.com/settings/event-submissions"} {
		if !strings.Contains(body.Text, want) || !strings.Contains(body.HTML, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(body.HTML, "<b>X</b>") {
		t.Error("content not escaped")
	}
}
