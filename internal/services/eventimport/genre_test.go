package eventimport

import (
	"context"
	"strings"
	"testing"
)

func TestCheckGenre(t *testing.T) {
	known := func(name string) bool { return normalize(name) == "argy" || normalize(name) == "solomun" }
	cases := []struct {
		name       string
		in         GenreInput
		decided    bool
		electronic bool
		reason     string // part of the reason
	}{
		{"techno in the title", GenreInput{Title: "Techno Night"}, true, true, `"techno" en el título`},
		{"genre field", GenreInput{Title: "Veta", Genre: "Tech House"}, true, true, `"tech house" en el género`},
		{"cumbia in the title", GenreInput{Title: "Noche de Cumbia y Techno"}, true, false, `"cumbia" en el título`},
		{"reggaeton with accent", GenreInput{Title: "REGGAETÓN PARTY"}, true, false, `"reggaeton"`},
		{"cachengue genre", GenreInput{Title: "La Previa", Genre: "Cachengue"}, true, false, `"cachengue" en el género`},
		{"themed 80s party", GenreInput{Title: "Fiesta Retro 80s"}, true, false, "en el título"},
		{"stand-up", GenreInput{Title: "Stand Up con Pepe"}, true, false, `"stand up"`},
		{"theatre category", GenreInput{Title: "Hamlet", Category: "Teatro"}, true, false, "categoría"},
		// On an electronic-only site a word in the title sends the event to Gemini instead.
		{"cuarteto on an electronic site goes to Gemini", GenreInput{Title: "Cuarteto en la playa", ElectronicSite: true}, false, false, `-4 "cuarteto" en el título`},
		{"Eleven Flow's 'Ciclo Rock a Buen Puerto'", GenreInput{Title: "CICLO ROCK A BUEN PUERTO - NICOLAS CENTURION - ULTRASAW", ElectronicSite: true}, false, false, `"rock" en el título`},
		{"the genre field still discards on an electronic site", GenreInput{Title: "Sábado", Genre: "Cumbia", ElectronicSite: true}, true, false, `"cumbia" en el género`},
		{"peña folklórica", GenreInput{Title: "Peña Folklórica de Fin de Año"}, true, false, `"pena folklorica"`},
		{"'vale la pena' is not a peña", GenreInput{Title: "La Montaña", Description: "Música electrónica en la terraza, vale la pena", ElectronicSite: true}, true, true, "solo de electrónica"},
		{"música electrónica in the description weighs 2", GenreInput{Title: "Stjepanek", Description: "Una noche de música electrónica con amigos b2b"}, true, true, `+2 "musica electronica" en la descripción`},
		{"pop up is not pop", GenreInput{Title: "Pop Up Techno"}, true, true, "techno"},
		{"plain name on an electronic site", GenreInput{Title: "Kika Aniversario", ElectronicSite: true}, true, true, "solo de electrónica"},
		{"plain name elsewhere is doubtful", GenreInput{Title: "Kika Aniversario"}, false, false, "sin ninguna señal"},
		{"two known artists", GenreInput{Title: "Domingo", Lineup: []string{"Argy", "Solomun"}}, true, true, "ya tocó en fiestas de root"},
		{"one known artist is not enough", GenreInput{Title: "Domingo", Lineup: []string{"Argy"}}, false, false, "Argy"},
		{"description alone is weak", GenreInput{Title: "Sábado", Description: "Una noche de house"}, false, false, "descripción"},
		{"rock in the description pulls down", GenreInput{Title: "Sábado", Description: "bandas de rock y pop en vivo"}, true, false, "descripción"},
	}
	for _, tc := range cases {
		got := CheckGenre(tc.in, known)
		if got.Decided != tc.decided || got.Electronic != tc.electronic || !strings.Contains(got.Reason, tc.reason) {
			t.Errorf("%s: got %+v, want decided=%v electronic=%v reason~%q", tc.name, got, tc.decided, tc.electronic, tc.reason)
		}
	}
}

func TestTermsInKeepsTheLongestTerm(t *testing.T) {
	got := termsIn(" " + normalize("Tech House & Afro House night") + " ")
	if strings.Join(got, ",") != "afro house,tech house" {
		t.Fatalf("%v", got)
	}
}

type recordingClassifier struct {
	verdict GenreVerdict
	asked   []string
}

func (r *recordingClassifier) Classify(_ context.Context, events []GenreInput) ([]GenreVerdict, error) {
	out := make([]GenreVerdict, len(events))
	for i, e := range events {
		r.asked = append(r.asked, e.Title)
		out[i] = r.verdict
	}
	return out, nil
}

func TestImporterAsksGeminiOnlyAboutDoubtfulEventsAndAppliesTheThreshold(t *testing.T) {
	techno := goodCandidate() // Genre "Techno": decided by its words
	doubtful := goodCandidate()
	doubtful.Title, doubtful.Genre, doubtful.StartsAt = "Sábado Largo", "", "2026-12-12T23:00"
	cumbia := goodCandidate()
	cumbia.Title, cumbia.Genre, cumbia.StartsAt = "Cumbia Power", "", "2026-12-19T23:00"
	pages := goodPages()
	for _, c := range []Candidate{doubtful, cumbia} {
		u := "https://tickets.example/" + slug(c.Title)
		pages.pages[u] = &Page{FinalURL: u, Title: c.Title, Text: normalize(c.Title + " ebano"), Images: []string{"https://tickets.example/f.png"}}
	}
	doubtful.TicketURL, cumbia.TicketURL = "https://tickets.example/sabado-largo", "https://tickets.example/cumbia-power"

	for _, tc := range []struct {
		name    string
		verdict GenreVerdict
		created int
	}{
		{"sure enough", GenreVerdict{Electronic: true, Confidence: 85, Reason: "sets de techno"}, 2},
		{"not sure enough", GenreVerdict{Electronic: true, Confidence: MinGeminiConfidence - 1, Reason: "puede ser"}, 1},
		{"says no", GenreVerdict{Electronic: false, Confidence: 95, Reason: "es una fiesta latina"}, 1},
	} {
		store := &fakeStore{}
		cls := &recordingClassifier{verdict: tc.verdict}
		imp, _ := newImporter([]Candidate{techno, doubtful, cumbia}, store, pages, &Place{Lat: -34.9, Lng: -56.16}, Options{DryRun: true})
		imp.Classifier = cls
		results, err := imp.Run(context.Background(), window)
		if err != nil {
			t.Fatal(err)
		}
		created, genre := 0, 0
		for _, r := range results {
			if r.Created {
				created++
			}
			if r.GenreDiscarded {
				genre++
				if !strings.HasPrefix(r.Reason, "descartado por género: ") {
					t.Errorf("%s: reason %q", tc.name, r.Reason)
				}
			}
		}
		if created != tc.created || genre != 3-tc.created {
			t.Errorf("%s: created %d, discarded by genre %d: %+v", tc.name, created, genre, results)
		}
		if strings.Join(cls.asked, ",") != "Sábado Largo" {
			t.Errorf("%s: only the doubtful event goes to Gemini, asked %v", tc.name, cls.asked)
		}
	}

	// No classifier: the doubtful one stays out, and says why.
	imp, _ := newImporter([]Candidate{doubtful}, &fakeStore{}, pages, &Place{Lat: -34.9, Lng: -56.16}, Options{DryRun: true})
	results, _ := imp.Run(context.Background(), window)
	if len(results) != 1 || results[0].Created || !strings.Contains(results[0].Reason, "sin clasificador") {
		t.Fatalf("%+v", results)
	}
}

func TestValeLaPenaIsNotAPena(t *testing.T) {
	got := CheckGenre(GenreInput{Title: "La Montaña", Description: "Una noche que vale la pena"}, nil)
	if got.Score != 0 || strings.Contains(got.Reason, "pena") {
		t.Fatalf("%+v", got)
	}
}
