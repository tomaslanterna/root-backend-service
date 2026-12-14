package eventimport

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"
)

// fakeSite serves fixed HTML/XML by URL, like a small website.
type fakeSite map[string]string

func (f fakeSite) Body(_ context.Context, u string, _ int64) ([]byte, error) {
	if body, ok := f[u]; ok {
		return []byte(body), nil
	}
	return nil, fmt.Errorf("%s respondió 404", u)
}

func (f fakeSite) Fetch(ctx context.Context, u string) (*Page, error) {
	body, err := f.Body(ctx, u, 0)
	if err != nil {
		return nil, err
	}
	base, _ := url.Parse(u)
	return parsePage(base, body), nil
}

func noneKnown(string) bool { return false }

// ldPage is an event page shaped like Entraste's (schema.org Event in JSON-LD).
func ldPage(name, start, venue, country, image string, geo string) string {
	loc := `{"@type":"Place","name":"` + venue + `","address":{"@type":"PostalAddress","streetAddress":"Punta del Este","addressLocality":"Punta del Este","addressCountry":"` + country + `"}` + geo + `}`
	return `<html><head><title>` + name + ` | Entradas</title>
<meta property="og:image" content="https://site.example/opengraph-image?x=1">
<script type="application/ld+json">{"@context":"https://schema.org","@type":"Event","name":"` + name + `","startDate":"` + start + `",
"eventStatus":"https://schema.org/EventScheduled","image":["` + image + `"],"location":` + loc + `,
"offers":{"@type":"AggregateOffer","lowPrice":30,"highPrice":85,"priceCurrency":"USD"}}</script></head>
<body><h1>` + name + `</h1><p>Entradas desde US$ 30 en ` + venue + `</p></body></html>`
}

func TestParseLDReadsTheEventsOfTicketSellers(t *testing.T) {
	evs := parseLD(`{"@context":"https://schema.org","@type":"Event","name":"Key Presenta Argy","startDate":"2027-01-16T02:00:00Z",
		"image":["https://storage.example/a.webp","https://storage.example/b.webp"],
		"location":{"@type":"Place","name":"Open Park","address":{"addressLocality":"Punta del Este","addressCountry":"UY"}},
		"performer":[{"@type":"Person","name":"Argy"}],
		"offers":{"@type":"AggregateOffer","lowPrice":30,"priceCurrency":"USD"}}`)
	if len(evs) != 1 {
		t.Fatalf("%+v", evs)
	}
	ev := evs[0]
	if ev.Venue != "Open Park" || ev.Locality != "Punta del Este" || len(ev.Images) != 2 || ev.Price == nil || *ev.Price != 30 ||
		ev.Currency != "USD" || len(ev.Performers) != 1 || ev.CountryCode() != "UY" {
		t.Fatalf("%+v", ev)
	}
	// Venti: coordinates in Mendoza, country AR.
	ar := parseLD(`{"@type":"Event","name":"La Finquita","startDate":"2026-12-12T21:00:00.000Z","location":{"name":"La Finquita",
		"geo":{"latitude":"-33.02","longitude":"-68.79"},"address":{"addressCountry":"AR"}},"offers":{"price":"35000","priceCurrency":"ARS"}}`)
	if len(ar) != 1 || ar[0].CountryCode() != "AR" {
		t.Fatalf("an event in Argentina must be recognised: %+v", ar)
	}
	// @graph, @type as a list, and a cancelled event.
	graph := parseLD(`{"@graph":[{"@type":"WebPage"},{"@type":["MusicEvent"],"name":"X","startDate":"2026-12-05","eventStatus":"https://schema.org/EventCancelled"}]}`)
	if len(graph) != 1 || !graph[0].Cancelled() {
		t.Fatalf("%+v", graph)
	}
	if parseLD(`{not json`) != nil {
		t.Error("broken JSON-LD is ignored")
	}
	pinamar := parseLD(`{"@type":"Event","name":"BQE Beach","startDate":"2027-01-03","location":{"name":"Boutique Pinamar &amp; Bar"}}`)
	if len(pinamar) != 1 || pinamar[0].CountryCode() != "" || pinamar[0].Venue != "Boutique Pinamar & Bar" {
		t.Errorf("no country is not proof of Uruguay, and entities are decoded: %+v", pinamar)
	}
	if parseLD(`{"@type":"Event","name":"X","startDate":"2027-01-03","location":{"name":"Y","address":{"addressRegion":"Maldonado"}}}`)[0].CountryCode() != "UY" {
		t.Error("a Uruguayan department places the event in Uruguay")
	}
}

func TestParsePagePutsTheDeclaredFlyerFirst(t *testing.T) {
	base, _ := url.Parse("https://mientrada.com.uy/evento/veta-123")
	page := parsePage(base, []byte(`<html><head>
<meta name="og:image" content="https://cdn.example/og.jpg?a=1&amp;b=2">
<meta name="twitter:image" content="https://cdn.example/tw.jpg">
<link rel="image_src" href="/linked.jpg">
<script type="application/ld+json">{"@type":"Event","name":"Veta","startDate":"2026-12-05T23:00:00-03:00","image":"/flyer.jpg","location":{"name":"Ébano"}}</script>
</head><body><p>General: $ 1.200</p></body></html>`))
	want := []string{"https://mientrada.com.uy/flyer.jpg", "https://cdn.example/og.jpg?a=1&b=2", "https://cdn.example/tw.jpg", "https://mientrada.com.uy/linked.jpg"}
	if strings.Join(page.Images, " ") != strings.Join(want, " ") {
		t.Errorf("images %v", page.Images)
	}
	if page.Event() == nil || page.Event().Venue != "Ébano" {
		t.Errorf("events %+v", page.Events)
	}
	if !strings.Contains(page.Visible, "$ 1.200") || strings.Contains(page.Visible, "@type") {
		t.Errorf("visible text %q", page.Visible)
	}
}

func TestSitemapSourceReadsOnlyNewEventsInUruguay(t *testing.T) {
	geo := `,"geo":{"@type":"GeoCoordinates","latitude":-34.93,"longitude":-54.93}`
	site := fakeSite{
		"https://site.example/sitemap.xml": `<urlset>
<url><loc>https://app.entraste.com/events/key-presenta-argy</loc><lastmod>2026-12-01</lastmod></url>
<url><loc>https://app.entraste.com/events/ya-cargado</loc></url>
<url><loc>https://app.entraste.com/events/en-mendoza</loc></url>
<url><loc>https://app.entraste.com/events/el-ano-que-viene</loc></url>
<url><loc>https://app.entraste.com/events/viejo</loc><lastmod>2025-01-01</lastmod></url>
<url><loc>https://app.entraste.com/privacy</loc></url>
</urlset>`,
		"https://app.entraste.com/events/key-presenta-argy": ldPage("Key Presenta Argy", "2027-01-16T02:00:00Z", "Open Park", "UY", "https://storage.example/argy.webp", geo),
		"https://app.entraste.com/events/en-mendoza":        ldPage("Fiesta en Mendoza", "2026-12-12T21:00:00Z", "La Finquita", "AR", "https://x/y.jpg", ""),
		"https://app.entraste.com/events/el-ano-que-viene":  ldPage("Lejos", "2027-08-01T21:00:00Z", "Open Park", "UY", "https://x/y.jpg", ""),
		"https://app.entraste.com/events/viejo":             ldPage("Viejo", "2026-12-20T21:00:00Z", "Open Park", "UY", "https://x/y.jpg", ""),
	}
	src := &SitemapSource{Site: "Entraste", Sitemap: "https://site.example/sitemap.xml", Web: site, MaxAge: 180 * 24 * time.Hour,
		Keep: func(u *url.URL) bool { return strings.HasPrefix(u.Path, "/events/") },
		Now:  func() time.Time { return time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC) }}
	known := func(u string) bool { return u == "https://app.entraste.com/events/ya-cargado" }
	got, err := src.List(context.Background(), window, known)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("want only the event in Uruguay inside the window, got %+v", got)
	}
	l := got[0]
	if l.Title != "Key Presenta Argy" || l.StartsAt.Format("2006-01-02 15:04") != "2027-01-15 23:00" || l.VenueName != "Open Park" ||
		l.City != "Punta del Este" || l.TicketURL != "https://app.entraste.com/events/key-presenta-argy" || l.Place == nil {
		t.Fatalf("%+v", l)
	}
	if l.Page.Images[0] != "https://storage.example/argy.webp" {
		t.Errorf("the JSON-LD flyer must come first: %v", l.Page.Images)
	}
}

func cobraPage(name, start, category string) string {
	return `<html><head><meta name="twitter:image" content="https://img.cobraticket.uy/flyer.jpg"><title>` + name + ` | CobraTicket</title></head>
<body><h1>` + name + `</h1><script>
const data = [null,{"type":"data","data":(function(a){return {props:{id:"eb21",code:"915720",webSalesQueueEnabled:false,name:"` + name + `",description:"<p>Pista Electronica</p>",startAt:"` + start + `",endAt:"2027-01-08 06:00:00",minAge:21,url:null,status:"PUBLISHED",statusText:"Publicado",account:{id:"9f",name:"SOMOS PHONE TEC",logo:{id:"04",urlThumb:"https://img.cobraticket.uy/logo.jpg"}},category:{id:"d0",name:"` + category + `"},image:{url:"https://img.cobraticket.uy/flyer.jpg"},imageCover:{url:"https://img.cobraticket.uy/cover.jpg"},location:{id:"d5",name:"Ruta 104",address:"Ruta 104",region:"Maldonado",locality:"La Barra",latlng:{lat:-34.870830649595355,lng:-54.819418306298815}}},meta:{title:"` + name + `",image:"https://img.cobraticket.uy/flyer.jpg"}}}(Array(0)))}];
</script></body></html>`
}

func TestCobraSourceReadsTheEmbeddedEvent(t *testing.T) {
	site := fakeSite{
		"https://cobraticket.uy/eventos":                 `<a href="/e/somos-phonetec-915720">x</a><a href="/e/somos-phonetec-915720">x</a><a href="/e/teatro-1">y</a><a href="/eventos">z</a>`,
		"https://cobraticket.uy/e/somos-phonetec-915720": cobraPage("SOMOS Phonetec", "2027-01-07 23:59:00", "Fiestas"),
		"https://cobraticket.uy/e/teatro-1":              `<html><body>sin datos</body></html>`,
	}
	got, err := (&CobraSource{Web: site, Base: "https://cobraticket.uy"}).List(context.Background(), window, noneKnown)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	l := got[0]
	if l.Title != "SOMOS Phonetec" || l.StartsAt.Format("2006-01-02 15:04") != "2027-01-07 23:59" || l.VenueName != "Ruta 104" ||
		l.City != "La Barra" || l.Category != "Fiestas" || l.Description != "Pista Electronica" ||
		l.TicketURL != "https://cobraticket.uy/e/somos-phonetec-915720" || l.Place == nil || l.Place.Department != "Maldonado" {
		t.Fatalf("%+v place=%+v", l, l.Place)
	}
	if l.Page.Images[0] != "https://img.cobraticket.uy/flyer.jpg" {
		t.Errorf("images %v", l.Page.Images)
	}
	if !isTicketHost("cobraticket.uy") || !isTicketHost("mientrada.com.uy") {
		t.Error("Cobra Ticket and MiEntrada are ticket sellers")
	}
}

type fakeSource struct {
	listings []Listing
	err      error
}

func (f fakeSource) Name() string { return "fake" }
func (f fakeSource) List(context.Context, Window, func(string) bool) ([]Listing, error) {
	return f.listings, f.err
}

type fakeClassifier struct {
	electronic map[string]bool
	err        error
}

func (f fakeClassifier) Classify(_ context.Context, events []GenreInput) ([]GenreVerdict, error) {
	if f.err != nil {
		return nil, f.err
	}
	out := make([]GenreVerdict, len(events))
	for i, e := range events {
		if f.electronic[e.Title] {
			out[i] = GenreVerdict{Electronic: true, Confidence: 90, Reason: "prueba"}
		}
	}
	return out, nil
}

func listing(t *testing.T, site fakeSite, u string) Listing {
	t.Helper()
	page, err := site.Fetch(context.Background(), u)
	if err != nil {
		t.Fatal(err)
	}
	l, ok := listingFromPage("test", page, window)
	if !ok {
		t.Fatalf("no listing in %s", u)
	}
	return l
}

func TestImporterCreatesEventsFromTicketSellers(t *testing.T) {
	geo := `,"geo":{"latitude":-34.93,"longitude":-54.93}`
	site := fakeSite{
		"https://app.entraste.com/events/key-presenta-argy": ldPage("Key Presenta Argy", "2027-01-16T02:00:00Z", "Open Park", "UY", "https://storage.example/argy.webp", geo),
		"https://app.entraste.com/events/obra-de-teatro":    ldPage("Obra de teatro", "2026-12-20T23:00:00Z", "Teatro Solís", "UY", "https://storage.example/t.webp", ""),
	}
	party := listing(t, site, "https://app.entraste.com/events/key-presenta-argy")
	play := listing(t, site, "https://app.entraste.com/events/obra-de-teatro")
	store := &fakeStore{}
	imp, up := newImporter(nil, store, fakePages{image: true}, nil, Options{})
	imp.Discoverer = nil
	imp.Sources = []Source{fakeSource{listings: []Listing{party, play}}}
	imp.Classifier = fakeClassifier{electronic: map[string]bool{"Key Presenta Argy": true}}
	imp.Tickets = noTickets{}
	results, err := imp.Run(context.Background(), window)
	if err != nil {
		t.Fatal(err)
	}
	if len(store.inserted) != 1 || len(up.keys) != 1 {
		t.Fatalf("results %+v", results)
	}
	ev := store.inserted[0]
	if ev.SourceURL != "https://app.entraste.com/events/key-presenta-argy" || ev.TicketURL != ev.SourceURL || ev.TicketSource != ev.SourceURL ||
		!ev.HasPlace || ev.Place.Lat != -34.93 {
		t.Fatalf("%+v", ev)
	}
	// The ticket reader found nothing: the seller's "desde" price is kept.
	if len(ev.Tiers) != 1 || *ev.Tiers[0].Price != 30 || ev.Tiers[0].Currency != "USD" {
		t.Fatalf("tiers %+v", ev.Tiers)
	}
	if len(imp.Problems()) != 0 {
		t.Errorf("problems %v", imp.Problems())
	}
}

type noTickets struct{}

func (noTickets) Fetch(context.Context, string, string, string, string, string, string) (string, []Tier, error) {
	return "", nil, errors.New("sin tandas")
}

func TestTicketSellerListingsStayOutWhenTheyCantBeClassified(t *testing.T) {
	site := fakeSite{"https://app.entraste.com/events/key-presenta-argy": ldPage("Key Presenta Argy", "2027-01-16T02:00:00Z", "Open Park", "UY", "https://storage.example/argy.webp", "")}
	party := listing(t, site, "https://app.entraste.com/events/key-presenta-argy")
	agenda := party
	agenda.Electronic = true
	store := &fakeStore{}
	imp, _ := newImporter(nil, store, fakePages{image: true}, &Place{Lat: -34.9, Lng: -54.9}, Options{})
	imp.Discoverer = nil
	imp.Sources = []Source{fakeSource{listings: []Listing{party}}, fakeSource{err: errors.New("sitemap caído")}}
	imp.Classifier = fakeClassifier{err: errors.New("Gemini 500")}
	imp.Run(context.Background(), window)
	if len(store.inserted) != 0 || len(imp.Problems()) != 2 {
		t.Fatalf("inserted %d, problems %v", len(store.inserted), imp.Problems())
	}
	// A site that only lists electronic music needs no classification.
	imp.Sources = []Source{fakeSource{listings: []Listing{agenda}}}
	imp.Run(context.Background(), window)
	if len(store.inserted) != 1 {
		t.Fatalf("problems %v", imp.Problems())
	}
}

func TestSearchFailuresAreReportedButTheRunGoesOn(t *testing.T) {
	store := &fakeStore{}
	imp, _ := newImporter([]Candidate{goodCandidate()}, store, goodPages(), &Place{Lat: -34.9, Lng: -56.1}, Options{})
	imp.Discoverer = partialDiscoverer{[]Candidate{goodCandidate()}}
	imp.Run(context.Background(), window)
	if len(store.inserted) != 1 || len(imp.Problems()) != 1 {
		t.Fatalf("inserted %d, problems %v", len(store.inserted), imp.Problems())
	}
}

type partialDiscoverer struct{ out []Candidate }

func (p partialDiscoverer) Discover(context.Context, Window) ([]Candidate, error) {
	return p.out, &PartialError{Problems: []string{"1 de 9 búsquedas con Gemini fallaron"}}
}

func TestOrphanFlyerIsDeletedWhenTheInsertFails(t *testing.T) {
	store := &fakeStore{failInsert: errors.New("conexión cerrada")}
	imp, up := newImporter([]Candidate{goodCandidate()}, store, goodPages(), &Place{Lat: -34.9, Lng: -56.1}, Options{})
	imp.Run(context.Background(), window)
	if len(up.keys) != 1 || len(up.deleted) != 1 || up.deleted[0] != up.keys[0] {
		t.Fatalf("uploaded %v deleted %v", up.keys, up.deleted)
	}
	if len(imp.Problems()) == 0 {
		t.Error("a failed insert is a problem of the run")
	}
}

func TestStoredTicketURLCountsAsDuplicate(t *testing.T) {
	date := time.Date(2026, 12, 5, 23, 0, 0, 0, time.UTC)
	existing := []Existing{{Title: "Otra cosa", Date: date.AddDate(0, 0, 3), TicketURL: "https://app.entraste.com/events/veta"}}
	if dup, _ := Duplicate(Event{Title: "Veta", StartsAt: date}, "https://app.entraste.com/events/veta", existing); !dup {
		t.Error("an event whose page is already stored as a ticket page is a duplicate")
	}
}

func TestTicketSourceMustBeTheSameSeller(t *testing.T) {
	page := "https://www.passline.com/eventos/veta"
	cases := map[string]string{
		"": page,
		"https://passline.com/eventos/veta?utm_source=ig": "https://passline.com/eventos/veta",
		"https://evil.example/veta":                       page,
		"https://app.entraste.com/events/veta":            page,
		"no es una url":                                   page,
		"https://www.passline.com/eventos/veta&quot;":     "https://www.passline.com/eventos/veta",
	}
	for reported, want := range cases {
		if got := ticketSource(reported, page); got != want {
			t.Errorf("%q: got %q want %q", reported, got, want)
		}
	}
}

func TestEscapedQuotesNeverStayInAURL(t *testing.T) {
	if got := cleanURL("https://images.example/photo?q=80&w=1200&auto=format&fit=crop&quot"); got != "https://images.example/photo?auto=format&fit=crop&q=80&w=1200" {
		t.Errorf("cleanURL: %s", got)
	}
	for raw, want := range map[string]string{
		"https://x.com/e/veta&quot;)":  "https://x.com/e/veta",
		"https://x.com/e/veta&quot;":   "https://x.com/e/veta",
		"https://x.com/e/veta.":        "https://x.com/e/veta",
		"https://x.com/e?a=1&amp;b=2;": "https://x.com/e?a=1&b=2",
		"https://x.com/e/veta&#34;,ok": "https://x.com/e/veta",
	} {
		if got := trimFoundURL(raw); got != want {
			t.Errorf("trimFoundURL(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestRobotsCrawlDelay(t *testing.T) {
	r := parseRobots("User-agent: *\nDisallow: /api\nAllow: /evento/*\nCrawl-delay: 10\n")
	if r.crawlDelay != 10*time.Second || !r.allows("/evento/x") || r.allows("/api/x") {
		t.Fatalf("%+v", r)
	}
}

func TestWebPSizeIsChecked(t *testing.T) {
	webp := func(w, h int) []byte {
		b := make([]byte, 20<<10)
		copy(b, "RIFF")
		copy(b[8:], "WEBPVP8X")
		put24 := func(at, v int) { b[at], b[at+1], b[at+2] = byte(v), byte(v>>8), byte(v>>16) }
		binary.LittleEndian.PutUint32(b[16:], 10)
		put24(24, w-1)
		put24(27, h-1)
		return b
	}
	if err := checkImage(webp(1080, 1350)); err != nil {
		t.Errorf("a 1080x1350 WebP flyer should pass: %v", err)
	}
	if checkImage(webp(200, 200)) == nil {
		t.Error("a 200x200 WebP thumbnail must be rejected")
	}
}

func TestGenericImageLooksAtTheFileNameOnly(t *testing.T) {
	for _, u := range []string{"https://x.com/img/logo-blanco.png", "https://x.com/static/default-share.jpg", "https://x.com/icons/apple-touch-icon.png"} {
		if !genericImage(u) {
			t.Errorf("%s is generic", u)
		}
	}
	for _, u := range []string{"https://default.cdn.example/flyers/veta.jpg", "https://x.com/f.jpg?logo=1", "https://img.cobraticket.uy/_Y_BEBGwabRkXvgN6TJu_.jpg",
		"https://storage.googleapis.com/entraste-media/1790691261_c64d77a9d0cb7fd3.webp"} {
		if genericImage(u) {
			t.Errorf("%s is a flyer", u)
		}
	}
}

func TestPromoterPathsAreDropped(t *testing.T) {
	for raw, want := range map[string]string{
		"https://cobraticket.uy/e/somos-phonetec-915720/amador-ibanez-894806":    "https://cobraticket.uy/e/somos-phonetec-915720",
		"https://www.passline.com/eventos/primero-sol-huma/fran-paverini-880501": "https://www.passline.com/eventos/primero-sol-huma",
		"https://cobraticket.uy/e/croqueta-join-the-experience-590567":           "https://cobraticket.uy/e/croqueta-join-the-experience-590567",
		"https://venti.live/evento/la-finquita/otra":                             "https://venti.live/evento/la-finquita/otra",
	} {
		if got := cleanURL(raw); got != want {
			t.Errorf("%s: got %s", raw, got)
		}
	}
}

func TestPagesOfAnotherDateAreRefused(t *testing.T) {
	ev := Event{Title: "Reveillon Punta del Este", StartsAt: time.Date(2027, 1, 2, 23, 0, 0, 0, time.UTC)}
	byURL := &Page{FinalURL: "https://www.logintkt.com/eventos/reveillon-punta-del-este-maca-2026-12-31/378scx258"}
	if dateConflict(byURL, ev) == "" {
		t.Error("a URL dated 31 December is not the page of a 2 January event")
	}
	byLD := &Page{FinalURL: "https://x.com/e/reveillon", Events: []LDEvent{{Name: "Reveillon", StartDate: "2026-12-31T23:00:00-03:00"}}}
	if dateConflict(byLD, ev) == "" {
		t.Error("the page's own event date counts")
	}
	same := &Page{FinalURL: "https://x.com/e/reveillon-2027-01-02", Events: []LDEvent{{Name: "Reveillon", StartDate: "2027-01-03T01:00:00-03:00"}}}
	if why := dateConflict(same, ev); why != "" {
		t.Errorf("same night: %s", why)
	}
	if dateConflict(&Page{FinalURL: "https://x.com/e/reveillon"}, ev) != "" {
		t.Error("a page with no date is not a conflict")
	}
}
