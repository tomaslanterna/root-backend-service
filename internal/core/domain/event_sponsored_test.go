package domain

import (
	"testing"
	"time"
)

func sponsoredEvent(id string, position int, day int) Event {
	return Event{ID: id, SponsoredPosition: &position, Date: time.Date(2026, 12, day, 22, 0, 0, 0, time.UTC)}
}

func sponsoredIDs(events []Event) string {
	out := ""
	for i, event := range events {
		if i > 0 {
			out += ","
		}
		out += event.ID
	}
	return out
}

func TestArrangeFeaturedPutsSponsoredInTheirPosition(t *testing.T) {
	events := []Event{{ID: "a"}, {ID: "b"}, sponsoredEvent("p1", 1, 27), {ID: "c"}, sponsoredEvent("p3", 3, 20)}
	got := sponsoredIDs(ArrangeFeatured(events, nil, NewDismissalSignals(nil, nil)))
	if got != "p1,a,p3,b,c" {
		t.Fatalf("got %s", got)
	}
}

func TestArrangeFeaturedKeepsSponsoredEvenIfDismissedOrNotMatchingInterests(t *testing.T) {
	techno, house := "techno", "house"
	events := []Event{{ID: "a", Genre: &techno}, {ID: "b", Genre: &house}, sponsoredEvent("p", 1, 27)}
	events[2].Genre = &techno
	signals := NewDismissalSignals([]string{"p", "a"}, []string{"techno"})
	got := sponsoredIDs(ArrangeFeatured(events, []string{"house"}, signals))
	if got != "p,b" {
		t.Fatalf("got %s", got)
	}
}

func TestArrangeFeaturedSamePositionAndBeyondTheEnd(t *testing.T) {
	events := []Event{{ID: "a"}, sponsoredEvent("late", 2, 30), sponsoredEvent("early", 2, 28), sponsoredEvent("far", 10, 1)}
	got := sponsoredIDs(ArrangeFeatured(events, nil, NewDismissalSignals(nil, nil)))
	if got != "a,early,late,far" {
		t.Fatalf("got %s", got)
	}
}

func TestArrangeFeaturedWithoutSponsoredIsRankFeatured(t *testing.T) {
	events := []Event{{ID: "a"}, {ID: "b"}}
	if got := sponsoredIDs(ArrangeFeatured(events, nil, NewDismissalSignals(nil, nil))); got != "a,b" {
		t.Fatalf("got %s", got)
	}
	zero := 0
	events = append(events, Event{ID: "z", SponsoredPosition: &zero})
	if got := sponsoredIDs(ArrangeFeatured(events, nil, NewDismissalSignals(nil, nil))); got != "a,b,z" {
		t.Fatalf("position 0 is not sponsored: %s", got)
	}
}
