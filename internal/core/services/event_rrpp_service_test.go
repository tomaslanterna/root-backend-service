package services

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"root-backend-service/internal/core/domain"
)

type fakeEventRRPPRepo struct {
	listed   []domain.EventRRPP
	assigned []int
	calls    int
	err      error
	roles    map[string]string
	events   []domain.RRPPAssignedEvent
	saved    []*string
	all      []domain.RRPPEventTicketLinks
}

func (f *fakeEventRRPPRepo) ListAllTicketLinks(context.Context, int) ([]domain.RRPPEventTicketLinks, error) {
	f.calls++
	return f.all, f.err
}

func (f *fakeEventRRPPRepo) ViewerRole(_ context.Context, userID string) (string, error) {
	return f.roles[userID], nil
}
func (f *fakeEventRRPPRepo) ListAssignedEvents(context.Context, string, int) ([]domain.RRPPAssignedEvent, error) {
	f.calls++
	return f.events, f.err
}
func (f *fakeEventRRPPRepo) SetTicketURL(_ context.Context, _, _ string, ticketURL *string) error {
	f.calls++
	f.saved = append(f.saved, ticketURL)
	return f.err
}

func (f *fakeEventRRPPRepo) InitSchema(context.Context) error { return nil }
func (f *fakeEventRRPPRepo) ListForEvent(context.Context, string) ([]domain.EventRRPP, error) {
	f.calls++
	return f.listed, f.err
}
func (f *fakeEventRRPPRepo) Assign(_ context.Context, _, _ string, position int) error {
	f.calls++
	f.assigned = append(f.assigned, position)
	return f.err
}
func (f *fakeEventRRPPRepo) Remove(context.Context, string, string) (bool, error) {
	f.calls++
	return true, f.err
}

func TestEventRRPPAssignValidation(t *testing.T) {
	event, user := uuid.NewString(), uuid.NewString()
	cases := []struct {
		name     string
		event    string
		user     string
		position int
		want     error
	}{
		{"valid", event, user, 1, nil},
		{"position zero", event, user, 0, nil},
		{"max position", event, user, domain.EventRRPPMaxPosition, nil},
		{"negative position", event, user, -1, domain.ErrInvalidRRPPPosition},
		{"position over smallint", event, user, domain.EventRRPPMaxPosition + 1, domain.ErrInvalidRRPPPosition},
		{"invalid event", "event-1", user, 1, domain.ErrInvalidID},
		{"invalid user", event, "", 1, domain.ErrInvalidID},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &fakeEventRRPPRepo{}
			err := NewEventRRPPService(repo).Assign(context.Background(), tc.event, tc.user, tc.position)
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if tc.want != nil && repo.calls != 0 {
				t.Fatal("invalid input must not reach the repository")
			}
			if tc.want == nil && (len(repo.assigned) != 1 || repo.assigned[0] != tc.position) {
				t.Fatalf("position not forwarded: %v", repo.assigned)
			}
		})
	}
}

func TestEventRRPPAssignPropagatesRepositoryErrors(t *testing.T) {
	for _, want := range []error{domain.ErrNotRRPP, domain.ErrUserNotFound, domain.ErrEventNotFound} {
		repo := &fakeEventRRPPRepo{err: want}
		if err := NewEventRRPPService(repo).Assign(context.Background(), uuid.NewString(), uuid.NewString(), 1); !errors.Is(err, want) {
			t.Fatalf("got %v, want %v", err, want)
		}
	}
}

func TestEventRRPPListNeverReturnsNil(t *testing.T) {
	repo := &fakeEventRRPPRepo{listed: nil}
	rrpps, err := NewEventRRPPService(repo).ListForEvent(context.Background(), uuid.NewString())
	if err != nil || rrpps == nil || len(rrpps) != 0 {
		t.Fatalf("expected an empty non-nil slice, got %#v (%v)", rrpps, err)
	}
	if _, err := NewEventRRPPService(repo).ListForEvent(context.Background(), "not-a-uuid"); !errors.Is(err, domain.ErrInvalidID) {
		t.Fatalf("invalid event id: %v", err)
	}
	repo.err = errors.New("db down")
	if _, err := NewEventRRPPService(repo).ListForEvent(context.Background(), uuid.NewString()); err == nil {
		t.Fatal("repository errors must be returned")
	}
}

func TestEventRRPPRemoveValidatesIDs(t *testing.T) {
	repo := &fakeEventRRPPRepo{}
	if _, err := NewEventRRPPService(repo).Remove(context.Background(), uuid.NewString(), "x"); !errors.Is(err, domain.ErrInvalidID) || repo.calls != 0 {
		t.Fatalf("got %v (calls=%d)", err, repo.calls)
	}
	removed, err := NewEventRRPPService(repo).Remove(context.Background(), uuid.NewString(), uuid.NewString())
	if err != nil || !removed {
		t.Fatalf("got %v %v", removed, err)
	}
}

func TestRRPPTicketLinkPermissions(t *testing.T) {
	event, rrpp, admin, other := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	roles := map[string]string{rrpp: "rrpp", admin: "ADMIN", other: "USER"}
	cases := []struct {
		name   string
		viewer string
		target string
		want   error
	}{
		{"own link", rrpp, rrpp, nil},
		{"admin on someone else", admin, rrpp, nil},
		{"user on an rrpp", other, rrpp, domain.ErrRRPPTicketLinkForbidden},
		{"rrpp on another rrpp", rrpp, other, domain.ErrRRPPTicketLinkForbidden},
		{"user on itself", other, other, domain.ErrRRPPTicketLinkForbidden},
		{"invalid target", rrpp, "me", domain.ErrInvalidID},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &fakeEventRRPPRepo{roles: roles}
			link, err := NewEventRRPPService(repo).SetTicketURL(context.Background(), tc.viewer, event, tc.target, " HTTPS://Tickets.Example.com/e/1?rp=x ")
			if !errors.Is(err, tc.want) {
				t.Fatalf("set: got %v, want %v", err, tc.want)
			}
			if tc.want != nil {
				if len(repo.saved) != 0 {
					t.Fatal("a rejected change must not reach the repository")
				}
				return
			}
			if link.TicketURL != "https://tickets.example.com/e/1?rp=x" || *repo.saved[0] != link.TicketURL || link.UserID != tc.target {
				t.Fatalf("unexpected link %+v saved %v", link, *repo.saved[0])
			}
			if err := NewEventRRPPService(repo).ClearTicketURL(context.Background(), tc.viewer, event, tc.target); err != nil || repo.saved[1] != nil {
				t.Fatalf("clear: %v %v", err, repo.saved)
			}
		})
	}
}

func TestRRPPTicketLinkRejectsInvalidURLsAndPropagatesNotAssigned(t *testing.T) {
	event, rrpp := uuid.NewString(), uuid.NewString()
	repo := &fakeEventRRPPRepo{roles: map[string]string{rrpp: "RRPP"}}
	var validation *domain.ValidationError
	if _, err := NewEventRRPPService(repo).SetTicketURL(context.Background(), rrpp, event, rrpp, "javascript:alert(1)"); !errors.As(err, &validation) || len(repo.saved) != 0 {
		t.Fatalf("invalid url: %v", err)
	}
	repo.err = domain.ErrRRPPNotAssigned
	if _, err := NewEventRRPPService(repo).SetTicketURL(context.Background(), rrpp, event, rrpp, "https://ticketera.com.uy/x"); !errors.Is(err, domain.ErrRRPPNotAssigned) {
		t.Fatalf("not assigned: %v", err)
	}
}

func TestMyTicketLinksOnlyForRRPPs(t *testing.T) {
	rrpp, admin := uuid.NewString(), uuid.NewString()
	repo := &fakeEventRRPPRepo{roles: map[string]string{rrpp: "RRPP", admin: "ADMIN"}}
	links, err := NewEventRRPPService(repo).MyTicketLinks(context.Background(), rrpp)
	if err != nil || links.Events == nil || len(links.Events) != 0 || repo.calls != 1 {
		t.Fatalf("an rrpp without events gets an empty list: %+v %v", links, err)
	}
	repo.events = []domain.RRPPAssignedEvent{{EventID: "e1"}}
	if links, _ = NewEventRRPPService(repo).MyTicketLinks(context.Background(), rrpp); len(links.Events) != 1 {
		t.Fatalf("events: %+v", links)
	}
	repo.calls = 0
	if links, err = NewEventRRPPService(repo).MyTicketLinks(context.Background(), admin); err != nil || len(links.Events) != 0 || repo.calls != 0 {
		t.Fatalf("someone without the RRPP role is not an official RRPP: %+v %v", links, err)
	}
}

func TestAllTicketLinksOnlyForAdmins(t *testing.T) {
	admin, rrpp := uuid.NewString(), uuid.NewString()
	repo := &fakeEventRRPPRepo{roles: map[string]string{admin: " admin ", rrpp: "RRPP"}}
	links, err := NewEventRRPPService(repo).AllTicketLinks(context.Background(), admin)
	if err != nil || links.Events == nil || len(links.Events) != 0 || repo.calls != 1 {
		t.Fatalf("admin gets an empty non-nil list: %+v %v", links, err)
	}
	repo.calls = 0
	if _, err := NewEventRRPPService(repo).AllTicketLinks(context.Background(), rrpp); !errors.Is(err, domain.ErrRRPPTicketLinkForbidden) || repo.calls != 0 {
		t.Fatalf("rrpp must be forbidden: %v (calls=%d)", err, repo.calls)
	}
	if _, err := NewEventRRPPService(repo).AllTicketLinks(context.Background(), "x"); !errors.Is(err, domain.ErrInvalidID) {
		t.Fatalf("invalid viewer: %v", err)
	}
}
