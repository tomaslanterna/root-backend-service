package postgres

import (
	"testing"

	"root-backend-service/internal/core/domain"
)

func TestEventDefaultEndSQLMatchesDomain(t *testing.T) {
	if got, want := eventDefaultEndSQL, hoursInterval(domain.EventDefaultDuration); got != want {
		t.Fatalf("eventDefaultEndSQL = %q, domain.EventDefaultDuration da %q", got, want)
	}
}
