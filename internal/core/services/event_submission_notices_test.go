package services

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"root-backend-service/internal/core/domain"
)

type fakeNotices struct {
	pending      []string
	fail         string
	sent, marked []string
}

func (f *fakeNotices) PendingTeamNotices(context.Context, int) ([]domain.AdminEventSubmission, error) {
	out := make([]domain.AdminEventSubmission, 0, len(f.pending))
	for _, id := range f.pending {
		out = append(out, domain.AdminEventSubmission{EventSubmission: domain.EventSubmission{ID: id}})
	}
	return out, nil
}

func (f *fakeNotices) MarkTeamNotified(_ context.Context, id string) error {
	f.marked = append(f.marked, id)
	return nil
}

func (f *fakeNotices) SendEventSubmissionNotification(_ context.Context, s domain.AdminEventSubmission) error {
	if s.ID == f.fail {
		return errors.New("provider down")
	}
	f.sent = append(f.sent, s.ID)
	return nil
}

func TestEventSubmissionNoticesMarksOnlyWhatWasSent(t *testing.T) {
	fake := &fakeNotices{pending: []string{"a", "b", "c"}, fail: "b"}
	if err := NewEventSubmissionNotices(fake, fake).Process(context.Background()); err == nil {
		t.Fatal("a failed email must be reported")
	}
	if want := []string{"a", "c"}; !reflect.DeepEqual(fake.sent, want) || !reflect.DeepEqual(fake.marked, want) {
		t.Fatalf("sent %v, marked %v", fake.sent, fake.marked)
	}
}

func TestEventSubmissionNoticesWithoutEmailKeepsThemPending(t *testing.T) {
	fake := &fakeNotices{pending: []string{"a"}}
	if err := NewEventSubmissionNotices(fake, nil).Process(context.Background()); err != nil || len(fake.marked) != 0 {
		t.Fatalf("marked %v, err %v", fake.marked, err)
	}
}
