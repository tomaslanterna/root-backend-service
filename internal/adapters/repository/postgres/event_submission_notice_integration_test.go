package postgres_test

import (
	"testing"

	"root-backend-service/internal/adapters/repository/postgres"
)

// SECURITY_TEST_DATABASE_URL=postgres://... go test ./internal/adapters/repository/postgres -run TestEventSubmissionTeamNotices -v
func TestEventSubmissionTeamNotices(t *testing.T) {
	db := openFullSchema(t)
	ana := db.user("ana")
	for _, status := range []string{"pending", "published", "rejected"} {
		db.exec(`INSERT INTO event_submissions(submitter_user_id, name, starts_at, venue_name, venue_address, flyer_key, submitter_role, contact, rights_confirmed, status)
		 VALUES ($1::uuid, $2, NOW(), 'v', 'a', 'k', 'organizer', 'ana@example.com', TRUE, $2)`, ana, status)
	}
	repo := postgres.NewEventSubmissionRepository(db.DB)
	pending, err := repo.PendingTeamNotices(db.ctx, 10)
	if err != nil || len(pending) != 1 || pending[0].Name != "pending" || pending[0].Contact != "ana@example.com" || pending[0].Submitter.UserID != ana {
		t.Fatalf("pending: %+v, %v", pending, err)
	}
	if err := repo.MarkTeamNotified(db.ctx, pending[0].ID); err != nil {
		t.Fatal(err)
	}
	if pending, err = repo.PendingTeamNotices(db.ctx, 10); err != nil || len(pending) != 0 {
		t.Fatalf("notified twice: %+v, %v", pending, err)
	}
	// Avisado sigue en revisión: la lista del ADMIN no cambia.
	if list, err := repo.AdminList(db.ctx, "pending", 10, 0); err != nil || len(list) != 1 {
		t.Fatalf("admin list: %+v, %v", list, err)
	}
}
