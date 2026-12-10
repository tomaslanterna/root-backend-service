package eventimport

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestDefaultExcludedIsWellFormed(t *testing.T) {
	for _, x := range DefaultExcluded {
		if _, err := time.Parse("2006-01-02", x.Date); err != nil {
			t.Errorf("%q: fecha %q", x.Title, x.Date)
		}
		if len(distinctive(x.Title)) == 0 {
			t.Errorf("%q no identifica a ningún evento", x.Title)
		}
		for _, u := range x.URLs {
			if u == "" || cleanURL(u) != u {
				t.Errorf("%q: URL %q, tendría que ser %q", x.Title, u, cleanURL(u))
			}
		}
	}
}

func TestExclusionFor(t *testing.T) {
	at := func(s string) time.Time {
		d, err := parseLocal(s)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	cases := []struct {
		name, title, start, url string
		want                    bool
	}{
		{"los borrados, con su título original", "Midnight!!! Despedida del Año (+27)", "2026-12-12T23:30", "", true},
		{"con otro título parecido", "Midnight Disco", "2026-12-12T23:30", "", true},
		{"anunciado para después de medianoche", "MIDNIGHT", "2026-12-13T00:30", "", true},
		{"título de Cobra Ticket", "Croqueta - Join The Experience", "2027-01-15T23:30", "", true},
		{"por la URL, aunque cambien el título", "Fiesta sorpresa", "2027-01-15T23:30", "https://cobraticket.uy/e/croqueta-join-the-experience-590567?utm_source=ig", true},
		{"otra fecha del mismo ciclo", "Midnight Disco", "2027-01-09T23:30", "", false},
		{"otra despedida la misma noche", "Despedida del Año", "2026-12-12T23:30", "", false},
		{"otra fiesta la misma noche", "Veta", "2027-01-15T23:30", "https://cobraticket.uy/e/veta-1", false},
	}
	for _, tc := range cases {
		got := exclusionFor(DefaultExcluded, Event{Title: tc.title, StartsAt: at(tc.start)}, tc.url) != nil
		if got != tc.want {
			t.Errorf("%s: excluido=%v", tc.name, got)
		}
	}
}

func TestImporterNeverCreatesExcludedEvents(t *testing.T) {
	place := &Place{Lat: -34.9, Lng: -56.16}
	cases := map[string]Exclusion{
		"título y fecha": {Title: "Veta", Date: "2026-12-05"},
		"URL":            {Title: "Otro nombre", Date: "2026-12-05", URLs: []string{"https://tickets.example/veta"}},
	}
	for name, x := range cases {
		store := &fakeStore{}
		imp, up := newImporter([]Candidate{goodCandidate()}, store, goodPages(), place, Options{})
		imp.Excluded = []Exclusion{x}
		results, err := imp.Run(context.Background(), window)
		if err != nil || len(results) != 1 || results[0].Created || !strings.Contains(results[0].Reason, "excluidos") {
			t.Errorf("%s: %+v %v", name, results, err)
		}
		if len(store.inserted) != 0 || len(up.keys) != 0 {
			t.Errorf("%s: escribió %v %v", name, store.inserted, up.keys)
		}
	}
}

type excludedSource struct{ listing Listing }

func (excludedSource) Name() string { return "fake" }

// List skips the pages the importer says it already knows, like the real sources.
func (f excludedSource) List(_ context.Context, _ Window, known func(string) bool) ([]Listing, error) {
	if known(f.listing.Page.FinalURL) {
		return nil, nil
	}
	return []Listing{f.listing}, nil
}

func TestExcludedPagesOfASiteAreNotCreated(t *testing.T) {
	page := goodPages().pages["https://tickets.example/veta"]
	listing := Listing{Event: Event{Title: "Veta", StartsAt: time.Date(2026, 12, 5, 23, 0, 0, 0, time.UTC), VenueName: "Ébano Mvd."}, Page: page, Electronic: true}
	for name, x := range map[string]Exclusion{
		"por URL, sin leer la página": {Title: "Otro nombre", Date: "2026-01-01", URLs: []string{"https://tickets.example/veta"}},
		"por título y fecha":          {Title: "Veta", Date: "2026-12-05"},
	} {
		store := &fakeStore{}
		imp, _ := newImporter(nil, store, goodPages(), &Place{Lat: -34.9, Lng: -56.16}, Options{})
		imp.Sources, imp.Excluded = []Source{excludedSource{listing}}, []Exclusion{x}
		if _, err := imp.Run(context.Background(), window); err != nil || len(store.inserted) != 0 {
			t.Errorf("%s: %v %v", name, store.inserted, err)
		}
	}
}
