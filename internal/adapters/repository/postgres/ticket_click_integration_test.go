package postgres_test

import (
	"errors"
	"testing"

	"root-backend-service/internal/adapters/repository/postgres"
	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/services"
)

// SECURITY_TEST_DATABASE_URL=postgres://... go test ./internal/adapters/repository/postgres -run TestTicketClicks -v
func TestTicketClicks(t *testing.T) {
	db := openFullSchema(t)
	ana, beto, fan := db.user("ana"), db.user("beto"), db.user("fan")
	db.exec(`UPDATE users SET role = 'RRPP' WHERE id IN ($1::uuid, $2::uuid)`, ana, beto)
	event := db.party()
	db.exec(`UPDATE events SET ticket_url = 'https://passline.com/x', slug = 'fiesta-x' WHERE id = $1::uuid`, event)
	db.exec(`INSERT INTO event_rrpps(event_id, user_id, position, ticket_url) VALUES ($1::uuid, $2::uuid, 1, 'https://passline.com/x?r=ana')`, event, ana)

	svc := services.NewTicketClickService(postgres.NewTicketClickRepository(db.DB))
	click := func(id, rp string, eventLink bool, want string) {
		t.Helper()
		got, err := svc.Click(db.ctx, id, domain.TicketClick{RRPP: rp, EventLink: eventLink})
		if err != nil || got.URL != want {
			t.Fatalf("click(%s, %s) = %+v, %v; want %s", id, rp, got, err, want)
		}
	}
	click(event, "", false, "https://passline.com/x")
	click("fiesta-x", "ANA", false, "https://passline.com/x?r=ana")
	click(event, ana, false, "https://passline.com/x?r=ana")
	click(event, "ana", true, "https://passline.com/x")
	click(event, "beto", false, "https://passline.com/x")
	click(event, "fan", false, "https://passline.com/x")
	if n := db.count(`SELECT COUNT(*) FROM event_ticket_clicks WHERE rrpp_id IS NULL`); n != 2 {
		t.Fatalf("sin rrpp: %d", n)
	}
	if _, err := svc.Click(db.ctx, "no-existe", domain.TicketClick{}); !errors.Is(err, domain.ErrEventNotFound) {
		t.Fatalf("evento inexistente: %v", err)
	}

	referrals := postgres.NewRRPPReferralRepository(db.DB)
	// Beto no es oficial ni trajo ningún "voy": igual ve el evento, por su clic.
	for id, want := range map[string]int{ana: 3, beto: 1} {
		panel, err := referrals.Panel(db.ctx, id, 10)
		if err != nil || len(panel.Events) != 1 || panel.Events[0].TicketClicks != want {
			t.Fatalf("panel: %+v, %v; want %d", panel, err, want)
		}
	}
	ranking, err := referrals.EventRanking(db.ctx, event)
	if err != nil || ranking.TicketClicks != 6 || len(ranking.RRPPs) != 2 {
		t.Fatalf("ranking: %+v, %v", ranking, err)
	}

	for _, role := range []string{"organizer", "fan"} {
		db.exec(`INSERT INTO event_submissions(submitter_user_id, name, starts_at, venue_name, venue_address, flyer_key, submitter_role, contact, rights_confirmed, status, published_event_id)
		 VALUES ($1::uuid, 'x', NOW(), 'v', 'a', 'k', $2, 'c', TRUE, 'published', $3::uuid)`, fan, role, event)
	}
	mine, err := postgres.NewEventSubmissionRepository(db.DB).ListMine(db.ctx, fan)
	if err != nil || len(mine) != 2 {
		t.Fatalf("mine: %+v, %v", mine, err)
	}
	for _, item := range mine {
		if organizer := item.SubmitterRole == "organizer"; organizer != (item.TicketClicks != nil) || (organizer && *item.TicketClicks != 6) {
			t.Fatalf("%s: clicks %v", item.SubmitterRole, item.TicketClicks)
		}
	}
	db.exec(`UPDATE events SET test_only = TRUE WHERE id = $1::uuid`, event)
	if _, err := svc.Click(db.ctx, event, domain.TicketClick{}); !errors.Is(err, domain.ErrEventNotFound) {
		t.Fatalf("evento de prueba: %v", err)
	}
}
