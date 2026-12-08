package eventimport

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestMentionsVenueOrDate(t *testing.T) {
	day := time.Date(2026, 12, 29, 23, 59, 0, 0, time.UTC)
	withVenue := &Page{Text: normalize("Roy Rosenfeld en Narbona Wine Lodge, Punta del Este")}
	withDate := &Page{Text: normalize("Entradas para el 29 de diciembre")}
	neither := &Page{Text: normalize("Roy Rosenfeld toca en Miami")}
	if !withVenue.MentionsVenueOrDate("NARBONA", day) || !withDate.MentionsVenueOrDate("NARBONA", day) {
		t.Error("a page naming the venue or the date should pass")
	}
	if neither.MentionsVenueOrDate("NARBONA", day) {
		t.Error("a page about another place and date must not pass")
	}
}

func TestFindFlyerRefusesPagesAboutAnotherEvent(t *testing.T) {
	ev := Event{Title: "Veta", VenueName: "Ébano Mvd.", StartsAt: time.Date(2026, 12, 5, 23, 0, 0, 0, time.UTC)}
	pages := goodPages()
	pages.pages["https://tickets.example/veta"].Text = normalize("veta")
	imp := &Importer{Pages: pages, Finder: fakeFinder{[]string{"https://tickets.example/veta"}}}
	// the page never mentions the venue or the date
	if _, err := imp.FindFlyer(context.Background(), ev); err == nil {
		t.Fatal("a page that doesn't mention venue or date must be refused")
	}
	pages.pages["https://tickets.example/veta"].Text = normalize("veta en ebano 5 de diciembre")
	res, err := imp.FindFlyer(context.Background(), ev)
	if err != nil || res.PageURL == "" || len(res.Data) == 0 {
		t.Fatalf("%+v %v", res, err)
	}
}

type fakeAgenda struct{ pages map[string]string }

func (f fakeAgenda) Body(_ context.Context, u string, _ int64) ([]byte, error) {
	if body, ok := f.pages[u]; ok {
		return []byte(body), nil
	}
	return nil, fmt.Errorf("404")
}
func (f fakeAgenda) DownloadImage(context.Context, string) ([]byte, string, error) {
	return pngBytes(600, 600), "image/png", nil
}

func agendaPage(name, start string) string {
	return `<script type="application/ld+json">[{"@type":"BreadcrumbList"},{"@type":"MusicEvent","name":"` + name + `","startDate":"` + start + `","location":{"name":"Museo Atchugarry"},"image":["https://img.example/f.jpg?width=1200&height=630&resize=cover","https://img.example/f.jpg?width=800&resize=contain"]}]</script>`
}

func TestAgendaSourceMatchesByDateAndName(t *testing.T) {
	sitemap := `<urlset><url><loc>https://agenda.example/arcana-adriatique</loc></url><url><loc>https://agenda.example/adriatique</loc></url><url><loc>https://agenda.example/artistas/adriatique</loc></url><url><loc>https://agenda.example/explorar</loc></url></urlset>`
	f := fakeAgenda{pages: map[string]string{
		"https://agenda.example/sitemap.xml":       sitemap,
		"https://agenda.example/arcana-adriatique": agendaPage("Arcana: Adriatique", "2027-01-03T16:00:00-03:00"),
		"https://agenda.example/adriatique":        agendaPage("Adriatique", "2026-09-25T22:00:00-03:00"), // same name, another date
	}}
	src := &AgendaSource{Web: f, Base: "https://agenda.example"}
	ev := Event{Title: "ADRIATIQUE", VenueName: "MACA", StartsAt: time.Date(2027, 1, 3, 23, 59, 0, 0, time.UTC)}
	res, err := src.FindFlyer(context.Background(), ev)
	if err != nil || res.PageURL != "https://agenda.example/arcana-adriatique" {
		t.Fatalf("%+v %v", res, err)
	}
	if !strings.Contains(res.ImageURL, "resize=contain") {
		t.Errorf("the full flyer rendition should be preferred, got %s", res.ImageURL)
	}
	// An event on a different date must not match, even with the same name.
	other := Event{Title: "ADRIATIQUE", StartsAt: time.Date(2027, 2, 14, 23, 0, 0, 0, time.UTC)}
	if _, err := src.FindFlyer(context.Background(), other); err == nil {
		t.Error("a different date must not match")
	}
	// An event with another name on the same date must not match either.
	unrelated := Event{Title: "WHOMADEWHO", StartsAt: ev.StartsAt}
	if _, err := src.FindFlyer(context.Background(), unrelated); err == nil {
		t.Error("a different event must not match")
	}
}

func TestSameDayToleratesPastMidnight(t *testing.T) {
	stored := time.Date(2027, 1, 2, 23, 59, 0, 0, time.UTC)
	for start, want := range map[string]bool{"2027-01-02": true, "2027-01-03T01:00:00-03:00": true, "2027-01-02T22:00:00-03:00": true, "2027-01-09": false, "mañana": false} {
		if sameDay(start, stored) != want {
			t.Errorf("%s: want %v", start, want)
		}
	}
}

func TestTicketPageMustBeASalePageOfThisEvent(t *testing.T) {
	ev := Event{Title: "BOX NYE 2027", VenueName: "LA BARRA", StartsAt: time.Date(2026, 12, 31, 23, 59, 0, 0, time.UTC)}
	if yearConflict("https://x.com/evento/box-nye-2027", ev) || yearConflict("https://x.com/evento/box-nye", ev) {
		t.Error("NYE 2027 is held on 31 December 2026")
	}
	if !yearConflict("https://x.com/evento/box-nye-2025", ev) {
		t.Error("a past edition must be rejected")
	}
	if salePageShape("https://passline.com/") || salePageShape("https://passline.com/eventos") || !salePageShape("https://passline.com/eventos/box-nye-2027") {
		t.Error("sale page shape")
	}
}

func TestFindTicketPage(t *testing.T) {
	ev := Event{Title: "Veta", VenueName: "Ébano Mvd.", StartsAt: time.Date(2026, 12, 5, 23, 0, 0, 0, time.UTC)}
	readable := &Page{FinalURL: "https://www.passline.com/eventos/veta-en-ebano", Title: "Veta en Ébano", Text: normalize(strings.Repeat("veta ebano 5 de diciembre ", 20))}
	pages := fakePages{pages: map[string]*Page{"https://www.passline.com/eventos/veta-en-ebano": readable}}
	imp := &Importer{Pages: pages, Finder: fakeFinder{[]string{
		"https://laproximafecha.com/evento/veta-ebano-20261205", // a listing site, not a seller
		"https://venti.live/evento/veta-2025",                   // another edition
		"https://www.passline.com/eventos/otra-fiesta-distinta", // doesn't name the event
		"https://www.passline.com/eventos/veta-en-ebano",
	}}}
	res, err := imp.FindTicketPage(context.Background(), ev)
	if err != nil || !res.Verified || res.URL != "https://www.passline.com/eventos/veta-en-ebano" {
		t.Fatalf("%+v %v", res, err)
	}
	// A seller page that can't be read is offered as unverified.
	imp.Pages = fakePages{pages: map[string]*Page{}}
	res, err = imp.FindTicketPage(context.Background(), ev)
	if err != nil || res.Verified {
		t.Fatalf("expected an unverified result: %+v %v", res, err)
	}
	// A readable page about another event is refused.
	imp.Pages = fakePages{pages: map[string]*Page{"https://www.passline.com/eventos/veta-en-ebano": {Title: "Otra", Text: normalize(strings.Repeat("otra cosa distinta ", 30))}}}
	if res, err = imp.FindTicketPage(context.Background(), ev); err == nil {
		t.Fatalf("must refuse a page about something else: %+v", res)
	}
}
