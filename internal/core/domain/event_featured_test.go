package domain

import "testing"

func TestRankFeaturedPutsInterestsFirstAndKeepsEveryEvent(t *testing.T) {
	minimal, techno := "Minimal", "Techno"
	events := []Event{{ID: "x", Genre: &minimal}, {ID: "y", Genre: &techno}, {ID: "z"}}
	if got := sponsoredIDs(RankFeatured(events, []string{"Techno"})); got != "y,x,z" {
		t.Fatalf("got %s", got)
	}
	if got := sponsoredIDs(RankFeatured(events, nil)); got != "x,y,z" {
		t.Fatalf("sin intereses: got %s", got)
	}
}
