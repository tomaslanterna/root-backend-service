package services

import (
	"context"
	"errors"
	"testing"

	"root-backend-service/internal/core/domain"
)

type ticketClickRepoFake struct {
	eventURL, rrppURL  string
	rrpps              map[string]string
	urlsErr, recordErr error
	recorded           []string
}

func (f *ticketClickRepoFake) FindRRPP(_ context.Context, aliasOrID string) (string, error) {
	return f.rrpps[aliasOrID], nil
}
func (f *ticketClickRepoFake) TicketURLs(_ context.Context, id, rrppID string) (string, string, string, error) {
	own := ""
	if rrppID != "" {
		own = f.rrppURL
	}
	return id, f.eventURL, own, f.urlsErr
}
func (f *ticketClickRepoFake) Record(_ context.Context, eventID, rrppID string) error {
	f.recorded = append(f.recorded, eventID+"|"+rrppID)
	return f.recordErr
}

func TestTicketClickPicksLinkAndCounts(t *testing.T) {
	const event, own = "https://passline.com/x", "https://passline.com/x?r=ana"
	rrpps := map[string]string{"ana": rrppPromo, rrppPromo: rrppPromo}
	for name, tc := range map[string]struct {
		eventURL, rrppURL string
		click             domain.TicketClick
		want, record      string
	}{
		"sin rrpp":                         {event, own, domain.TicketClick{}, event, "e|"},
		"alias con link propio":            {event, own, domain.TicketClick{RRPP: "@Ana"}, own, "e|" + rrppPromo},
		"por id":                           {event, own, domain.TicketClick{RRPP: rrppPromo}, own, "e|" + rrppPromo},
		"rrpp sin link propio":             {event, "", domain.TicketClick{RRPP: "ana"}, event, "e|" + rrppPromo},
		"botón oficial, igual lo cuenta":   {event, own, domain.TicketClick{RRPP: "ana", EventLink: true}, event, "e|" + rrppPromo},
		"alias que no es rrpp":             {event, own, domain.TicketClick{RRPP: "juan"}, event, "e|"},
		"alias inválido":                   {event, own, domain.TicketClick{RRPP: "<x>"}, event, "e|"},
		"solo el rrpp tiene link":          {"", own, domain.TicketClick{RRPP: "ana"}, own, "e|" + rrppPromo},
		"link propio raro: usa el general": {event, "javascript:alert(1)", domain.TicketClick{RRPP: "ana"}, event, "e|" + rrppPromo},
	} {
		t.Run(name, func(t *testing.T) {
			repo := &ticketClickRepoFake{eventURL: tc.eventURL, rrppURL: tc.rrppURL, rrpps: rrpps}
			got, err := NewTicketClickService(repo).Click(context.Background(), "e", tc.click)
			if err != nil || got.URL != tc.want {
				t.Fatalf("got %+v, %v; want %s", got, err, tc.want)
			}
			if len(repo.recorded) != 1 || repo.recorded[0] != tc.record {
				t.Fatalf("recorded %v, want %s", repo.recorded, tc.record)
			}
		})
	}
}

func TestTicketClickWithoutLinkCountsNothing(t *testing.T) {
	for _, raw := range []string{"", "javascript:alert(1)", "/events", "https://"} {
		repo := &ticketClickRepoFake{eventURL: raw}
		if _, err := NewTicketClickService(repo).Click(context.Background(), "e", domain.TicketClick{}); !errors.Is(err, domain.ErrNoTicketURL) {
			t.Fatalf("%q: err %v", raw, err)
		}
		if len(repo.recorded) != 0 {
			t.Fatalf("%q: recorded %v", raw, repo.recorded)
		}
	}
}

func TestTicketClickNeverBlocksThePurchase(t *testing.T) {
	repo := &ticketClickRepoFake{eventURL: "https://passline.com/x", recordErr: errors.New("db down")}
	if got, err := NewTicketClickService(repo).Click(context.Background(), "e", domain.TicketClick{}); err != nil || got.URL == "" {
		t.Fatalf("got %+v, %v", got, err)
	}
}
