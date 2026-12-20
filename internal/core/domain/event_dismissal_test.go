package domain

import "testing"

func genreEvent(id, genre string) Event {
	event := Event{ID: id, Title: id}
	if genre != "" {
		event.Genre = &genre
	}
	return event
}

func ids(events []Event) []string {
	out := make([]string, len(events))
	for i, event := range events {
		out[i] = event.ID
	}
	return out
}

func TestNormalizeDismissSource(t *testing.T) {
	for in, want := range map[string]string{"": "menu", "menu": "menu", " Featured ": "featured"} {
		got, err := NormalizeDismissSource(in)
		if err != nil || got != want {
			t.Fatalf("NormalizeDismissSource(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := NormalizeDismissSource("swipe"); err != ErrInvalidDismissSource {
		t.Fatalf("want ErrInvalidDismissSource, got %v", err)
	}
}

func TestRankFeaturedDropsDismissedAndLowersSimilar(t *testing.T) {
	events := []Event{
		genreEvent("a", "Hard Techno"),
		genreEvent("b", "House, Disco"),
		genreEvent("c", "Hard Techno"),
		genreEvent("d", "Melodic Techno"),
	}
	signals := NewDismissalSignals([]string{"a"}, []string{"hard techno"})
	got := ids(RankFeatured(events, nil, signals))
	want := []string{"b", "d", "c"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestRankFeaturedInterestsStillWinOverOneDismissal(t *testing.T) {
	events := []Event{genreEvent("x", "Minimal"), genreEvent("y", "Techno")}
	// Le gusta el Techno y descartó un evento de Techno: +3 por interés, -2 por el descarte, igual gana.
	signals := NewDismissalSignals([]string{"old"}, []string{"Techno"})
	got := ids(RankFeatured(events, []string{"Techno"}, signals))
	if got[0] != "y" {
		t.Fatalf("got %v, want y first", got)
	}
}

func TestRankFeaturedWithoutSignalsKeepsOrder(t *testing.T) {
	events := []Event{genreEvent("1", "House"), genreEvent("2", "")}
	got := ids(RankFeatured(events, nil, NewDismissalSignals(nil, nil)))
	if got[0] != "1" || got[1] != "2" {
		t.Fatalf("got %v", got)
	}
}
