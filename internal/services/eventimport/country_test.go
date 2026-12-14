package eventimport

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestCountryAt(t *testing.T) {
	for _, tc := range []struct {
		name     string
		lat, lng float64
		want     string
	}{
		{"Montevideo", -34.9011, -56.1645, "UY"},
		{"Punta del Este", -34.9143, -54.8770, "UY"},
		{"CABA", -34.6037, -58.3816, "AR"},
		{"Mar del Plata", -38.0958, -57.5513, "AR"},
		{"Mendoza", -32.8895, -68.8458, "AR"},
		{"Bariloche", -41.1335, -71.3103, "AR"},
		{"Posadas", -27.3671, -55.8961, "AR"},
		{"Porto Alegre", -30.0346, -51.2177, ""},
		{"Santiago de Chile", -33.4489, -70.6693, "AR"}, // a box, not a border: the page's country wins over it
	} {
		got := ""
		if c := CountryAt(tc.lat, tc.lng); c != nil {
			got = c.Code
		}
		if got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestLDCountryCode(t *testing.T) {
	ld := func(loc string) LDEvent {
		return parseLD(`{"@type":"MusicEvent","name":"X","startDate":"2027-01-01T01:00:00-03:00","location":` + loc + `}`)[0]
	}
	for _, tc := range []struct{ loc, want string }{
		{`{"name":"Kika","address":{"addressCountry":"AR"}}`, "AR"},
		{`{"name":"Open Park","address":"José Cuneo, Maldonado, 20000, Uruguay","geo":{"latitude":-34.91,"longitude":-54.88}}`, "UY"},
		{`{"name":"Mar del Plata","address":{"streetAddress":"Ruta 11 Alfar, B7600 Mar del Plata, Provincia de Buenos Aires, Argentina"}}`, "AR"},
		{`{"name":"X","address":{"addressRegion":"Provincia de Córdoba"}}`, "AR"},
		{`{"name":"X","address":{"addressRegion":"Canelones"}}`, "UY"},
		{`{"name":"X","address":{"addressRegion":"Río Negro"}}`, ""}, // department and province
		{`{"name":"X","address":{"addressRegion":"Colonia"}}`, ""},
		{`{"name":"X","address":{"addressCountry":"Chile"}}`, "?"},
	} {
		if got := ld(tc.loc).CountryCode(); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.loc, got, tc.want)
		}
	}
}

func TestZoneFor(t *testing.T) {
	for _, tc := range []struct {
		country, region, city, address string
		lat, lng                       float64
		point                          bool
		want                           string
	}{
		{"UY", "Maldonado", "La Barra", "", -34.91, -54.8, true, "Maldonado"},
		{"UY", "Departamento de Montevideo", "", "", 0, 0, false, "Montevideo"},
		{"AR", "Ciudad Autónoma de Buenos Aires", "", "", 0, 0, false, "CABA y GBA"},
		{"AR", "Buenos Aires", "Isidro Casanova", "", -34.70155, -58.59631, true, "CABA y GBA"},
		{"AR", "", "", "Ruta 11 Alfar, B7600 Mar del Plata, Provincia de Buenos Aires, Argentina", -38.09, -57.55, true, "Mar del Plata"},
		{"AR", "Córdoba", "Córdoba", "", -31.4, -64.18, true, "Córdoba"},
		{"AR", "Neuquén", "Cipolletti", "", -38.93, -67.99, true, "Neuquén y Alto Valle"},
		{"AR", "Salta", "Cafayate", "", -26.07, -65.97, true, "Salta"},
		{"AR", "Buenos Aires", "Pueblo Desconocido", "", 0, 0, false, ""},
	} {
		if got := zoneFor(tc.country, tc.region, tc.city, tc.address, tc.lat, tc.lng, tc.point); got != tc.want {
			t.Errorf("%+v: %q", tc, got)
		}
	}
}

func TestValidateReadsTimeInTheEventsCountry(t *testing.T) {
	ev, err := Validate(Candidate{Title: "Kika Aniversario", VenueName: "Kika", StartsAt: "2026-12-17T02:59:00Z", Country: "AR", Region: "CABA"}, window)
	if err != nil || ev.Country != "AR" || ev.Region != "CABA" || ev.StartsAt.Format("2006-01-02 15:04") != "2026-12-16 23:59" {
		t.Fatalf("%+v %v", ev, err)
	}
	ev, _ = Validate(Candidate{Title: "Veta", VenueName: "Ébano", StartsAt: "2026-12-05T23:00"}, window)
	if ev.Country != "UY" {
		t.Errorf("no country is Uruguay: %q", ev.Country)
	}
}

func TestListingFromPageInBothCountries(t *testing.T) {
	page := func(country, geo string) *Page {
		return parsePage(mustURL("https://venti.live/evento/x"), []byte(`<script type="application/ld+json">{"@type":"Event","name":"Rufus Live",
"startDate":"2026-12-20T23:00:00-03:00","location":{"name":"Kika","address":{"addressLocality":"CABA","addressRegion":"CABA","addressCountry":"`+country+`"}`+geo+`}}</script>`))
	}
	geo := `,"geo":{"latitude":-34.586,"longitude":-58.433}`
	l, ok := listingFromPage("Venti", page("AR", geo), window, "UY", "AR")
	if !ok || l.Country != "AR" || l.Place == nil || l.Place.Department != "CABA y GBA" || l.Region != "CABA" {
		t.Fatalf("%v %+v %+v", ok, l.Event, l.Place)
	}
	if _, ok := listingFromPage("Venti", page("AR", geo), window, "UY"); ok {
		t.Error("an Argentine event is left out of a Uruguay-only run")
	}
	if l, ok := listingFromPage("Venti", page("", ""), window, "UY", "AR"); !ok || l.Country != "AR" {
		t.Error("no country field, but CABA can only be in Argentina")
	}
	nowhere := parsePage(mustURL("https://venti.live/evento/y"), []byte(`<script type="application/ld+json">{"@type":"Event","name":"Rufus Live",
"startDate":"2026-12-20T23:00:00-03:00","location":{"name":"Kika"}}</script>`))
	if _, ok := listingFromPage("Venti", nowhere, window, "UY", "AR"); ok {
		t.Error("with two countries, a page that doesn't say where it is stays out")
	}
	// Coordinates outside the country the page names are not used.
	l, ok = listingFromPage("Venti", page("AR", `,"geo":{"latitude":-34.9,"longitude":-56.16}`), window, "UY", "AR")
	if !ok || l.Country != "AR" || l.Place != nil {
		t.Fatalf("%v %+v", ok, l.Place)
	}
}

func TestFixCurrencies(t *testing.T) {
	p := func(v float64) *float64 { return &v }
	tiers := func(currency string, price float64) []Tier {
		return []Tier{{Name: "General", Price: p(price), Currency: currency}}
	}
	for _, tc := range []struct {
		name         string
		tiers        []Tier
		pageCurrency string
		ticketURL    string
		country      Country
		want         string
	}{
		{"plain $ on an Argentine seller", tiers("$", 25000), "", "https://www.venti.com.ar/evento/x", CountryAR, "ARS"},
		{"plain $ on a Uruguayan seller", tiers("$", 1200), "", "https://redtickets.uy/evento/x", CountryUY, "UYU"},
		{"no currency, the page says ARS", tiers("", 35000), "ARS", "https://passline.com/eventos/x", CountryUY, "ARS"},
		// Venti's Punta del Este pages declare USD next to peso amounts.
		{"ARTBAT as Venti shows it: pesos marked USD on a USD page", tiers("USD", 226875), "USD", "https://venti.live/evento/artbat-mind-against-mariano-mellino", CountryUY, "ARS"},
		{"COLYN as Venti shows it", tiers("USD", 70600), "USD", "https://venti.live/evento/colyn-27-de-diciembre-en-pde/", CountryUY, "ARS"},
		{"no currency on a USD page, peso amount", tiers("", 70600), "USD", "https://venti.live/evento/colyn-27-de-diciembre-en-pde/", CountryUY, "ARS"},
		{"big USD on a seller that doesn't say: the country's", tiers("USD", 5000), "", "https://passline.com/eventos/x", CountryUY, "UYU"},
		{"no currency at all: the country's", tiers("", 900), "", "https://passline.com/eventos/x", CountryUY, "UYU"},
		{"ARTBAT: pesos marked USD, the page says ARS", tiers("USD", 226875), "ARS", "https://venti.live/evento/artbat", CountryUY, "ARS"},
		{"COLYN: pesos marked USD on an .ar seller", tiers("USD", 54450), "", "https://www.venti.com.ar/evento/colyn", CountryUY, "ARS"},
		{"a real dollar price stays", tiers("USD", 60), "", "https://venti.live/evento/x", CountryUY, "USD"},
		{"U$S is dollars", tiers("U$S", 45), "", "https://redtickets.uy/x", CountryUY, "USD"},
		{"$U is pesos uruguayos", tiers("$U", 1500), "", "https://passline.com/x", CountryUY, "UYU"},
	} {
		got := fixCurrencies(tc.tiers, tc.pageCurrency, tc.ticketURL, tc.country)
		if got[0].Currency != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got[0].Currency, tc.want)
		}
	}
}

func TestFromPriceDoesNotMixCurrencies(t *testing.T) {
	p := func(v float64) *float64 { return &v }
	price := fromPrice([]Tier{{Name: "General", Price: p(2000), Currency: "UYU"}, {Name: "Mesa", Price: p(50), Currency: "USD"}})
	if price != 2000.0 {
		t.Fatalf("%v", price)
	}
}

func TestNominatimAsksWithProvinceAndCountry(t *testing.T) {
	var queries []url.Values
	answers := map[string]string{
		// The street alone exists in CABA: wrong province.
		"Bv. Las Heras 104, Córdoba, Córdoba, Argentina": `[{"lat":"-34.58","lon":"-58.41","address":{"state":"Ciudad Autónoma de Buenos Aires","city":"Buenos Aires"}}]`,
		"Alma de Diamante, Córdoba, Córdoba, Argentina":  `[{"lat":"-31.405188","lon":"-64.18066","address":{"state":"Córdoba","city":"Córdoba"}}]`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.Query())
		fmt.Fprint(w, firstNonEmpty(answers[r.URL.Query().Get("q")], "[]"))
	}))
	defer srv.Close()
	n := NewNominatim()
	n.BaseURL = srv.URL
	place, err := n.Geocode(context.Background(), GeoQuery{Venue: "Alma de Diamante", Address: "Bv. Las Heras 104", City: "Córdoba", Region: "Córdoba", Country: CountryAR})
	if err != nil || place == nil || place.Lat != -31.405188 || place.Department != "Córdoba" {
		t.Fatalf("%+v %v", place, err)
	}
	for _, q := range queries {
		if q.Get("countrycodes") != "ar" || !strings.HasSuffix(q.Get("q"), ", Argentina") {
			t.Errorf("query %v", q)
		}
	}
	// A point in Uruguay is never an Argentine venue.
	answers = map[string]string{"Sala X, Argentina": `[{"lat":"-34.9","lon":"-56.16","address":{"state":"Montevideo"}}]`}
	if place, _ := n.Geocode(context.Background(), GeoQuery{Venue: "Sala X", Country: CountryAR}); place != nil {
		t.Fatalf("%+v", place)
	}
}

func TestDuplicateAcrossCountries(t *testing.T) {
	night := time.Date(2026, 12, 19, 23, 0, 0, 0, time.UTC)
	baires := []Existing{{Title: "Jay de Lys", Location: "Punta Carrasco", Date: night, Country: "AR", Lat: -34.5657, Lng: -58.4009, HasPoint: true}}
	punta := Event{Title: "Jay de Lys", VenueName: "Ocean Club", StartsAt: night.Add(20 * time.Hour), Country: "UY"}
	if dup, _ := Duplicate(punta, "", baires); dup {
		t.Error("the same DJ in another country the next night is another event")
	}
	same := Event{Title: "JAY DE LYS", VenueName: "Punta Carrasco", StartsAt: night, Country: "AR"}
	if dup, _ := Duplicate(same, "", baires); !dup {
		t.Error("same title, same night, same country is a duplicate")
	}
	if dup, _ := duplicateNear(same, -32.9, -68.8, baires); dup {
		t.Error("over 50 km apart is never the same event")
	}
	if dup, _ := Duplicate(punta, "", []Existing{{Title: "Jay de Lys", Date: night}}); !dup {
		t.Error("a stored event with no country still matches")
	}
}

func TestBomboSourceTakesTheVenueFromTheList(t *testing.T) {
	list := `<html>...self.__next_f.push([1,"{\"href\":\"/evento/svg-desert-in-me-6ace\",\"x\":1,\"className\":\"hidden sm:block\",\"children\":\"Acceso Punta Carrasco · CABA\"}"])
{\"href\":\"/evento/ano-nuevo-mute-6ac7\",\"className\":\"hidden sm:block\",\"children\":\"Mute · Mar del Plata\"}</html>`
	event := func(name, start, street string, lat, lng float64) string {
		return fmt.Sprintf(`<html><head><title>%s | Entradas en BOMBO</title>
<meta property="og:image" content="https://files.wearebombo.com/events/banner.webp">
<link rel="preload" as="image" href="https://files.wearebombo.com/events/square.webp"/>
<script type="application/ld+json">{"@type":"MusicEvent","name":"%s","startDate":"%s","location":{"@type":"MusicVenue","name":"Ciudad",
"address":{"@type":"PostalAddress","streetAddress":"%s"},"geo":{"latitude":%f,"longitude":%f}},
"offers":[{"@type":"Offer","name":"TIER 3","price":102000,"priceCurrency":"ARS"}]}</script></head></html>`, name, name, start, street, lat, lng)
	}
	site := fakeSite{
		"https://wearebombo.com/eventos/ar":                   list,
		"https://wearebombo.com/evento/svg-desert-in-me-6ace": event("SVG Desert in Me", "2026-12-19T23:00:00.000-03:00", "Av. Costanera Rafael Obligado, CABA, Argentina", -34.5657, -58.4009),
		"https://wearebombo.com/evento/ano-nuevo-mute-6ac7":   event("Año Nuevo en Mute", "2027-01-01T01:00:00.000-03:00", "Ruta 11 Alfar, B7600 Mar del Plata, Provincia de Buenos Aires, Argentina", -38.0958, -57.5513),
	}
	got, err := (&BomboSource{Web: site, Base: "https://wearebombo.com"}).List(context.Background(), window, noneKnown)
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	byTitle := map[string]Listing{}
	for _, l := range got {
		byTitle[l.Title] = l
	}
	svg, mute := byTitle["SVG Desert in Me"], byTitle["Año Nuevo en Mute"]
	if svg.VenueName != "Acceso Punta Carrasco" || svg.Country != "AR" || !svg.Electronic || svg.Place == nil || svg.Place.Department != "CABA y GBA" {
		t.Errorf("%+v %+v", svg.Event, svg.Place)
	}
	if mute.VenueName != "Mute" || mute.City != "Mar del Plata" || mute.Place == nil || mute.Place.Department != "Mar del Plata" {
		t.Errorf("%+v %+v", mute.Event, mute.Place)
	}
	if !contains(svg.Page.Images, "https://files.wearebombo.com/events/square.webp") {
		t.Errorf("the preloaded square flyer is a candidate: %v", svg.Page.Images)
	}
}

func TestElevenFlowAndSoldOutKeepUpcomingDatedPages(t *testing.T) {
	w := Window{From: time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC), To: time.Date(2027, 2, 12, 0, 0, 0, 0, time.UTC)}
	for loc, want := range map[string]bool{
		"https://soldout.ar/eventos/solomun-pde-2026-12-29":            true,
		"https://soldout.ar/eventos/viejo-2026-11-01":                  false,
		"https://elevenflow.app/events/aniversario-kika-20261216-san7": true,
		"https://elevenflow.app/events/lejos-20270601-ab12":            false,
		"https://soldout.ar/eventos/sin-fecha":                         true,
	} {
		if got := datedURLInWindow(loc, w); got != want {
			t.Errorf("%s: %v", loc, got)
		}
	}
	list := `<a href="/events/aniversario-kika-20261216-san7">Kika</a><a href="/events/viejo-20261101-aaaa">x</a>`
	site := fakeSite{
		"https://elevenflow.app/fiestas-electronicas-en-buenos-aires": list,
		"https://elevenflow.app/events/aniversario-kika-20261216-san7": `<script type="application/ld+json">{"@type":"MusicEvent","name":"Aniversario Kika",
"startDate":"2026-12-16T23:59:00-03:00","location":{"@type":"MusicVenue","name":"Kika","address":{"streetAddress":"Honduras 5339","addressLocality":"CABA",
"addressRegion":"CABA","addressCountry":"AR"},"geo":{"latitude":-34.5862,"longitude":-58.4331}}}</script>`,
	}
	src := &ListPageSource{Site: "Eleven Flow", Base: "https://elevenflow.app", Lists: []string{"/fiestas-electronicas-en-buenos-aires", "/no-existe"},
		Link: elevenFlowLink, Filter: datedURLInWindow, Countries: []string{"AR"}, Web: site}
	got, err := src.List(context.Background(), w, noneKnown)
	if err != nil || len(got) != 1 || got[0].Country != "AR" || got[0].VenueName != "Kika" || got[0].Place.Department != "CABA y GBA" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestDefaultSourcesPerCountry(t *testing.T) {
	names := func(srcs []Source) string {
		var out []string
		for _, s := range srcs {
			out = append(out, s.Name())
		}
		return strings.Join(out, ",")
	}
	if got := names(DefaultSources(nil, "AR")); got != "Venti,Sold Out,Bombo,Eleven Flow" {
		t.Errorf("AR: %s", got)
	}
	if got := names(DefaultSources(nil, "UY")); !strings.HasPrefix(got, "agendaelectronica.uy,") || strings.Contains(got, "Bombo") {
		t.Errorf("UY: %s", got)
	}
	if got := names(DefaultSources(nil)); !strings.Contains(got, "Bombo") || !strings.Contains(got, "Entraste") {
		t.Errorf("both: %s", got)
	}
	// Eleven Flow's agendas mix graduation, pop and salsa parties: no bonus.
	for _, s := range DefaultSources(nil, "AR") {
		if l, ok := s.(*ListPageSource); ok && l.Site == "Eleven Flow" && l.Electronic {
			t.Error("Eleven Flow is not an electronic-only site")
		}
	}
}

func TestStructurePromptCarriesTheFindings(t *testing.T) {
	from := time.Date(2026, 12, 14, 0, 0, 0, 0, Montevideo)
	p := structurePrompt("1. Music On PDE 2027, Open Park", []string{"https://wearebombo.com/evento/x"}, CountryUY, Window{From: from, To: from.AddDate(0, 0, 60)})
	if !strings.Contains(p, "HALLAZGOS:\n1. Music On PDE 2027, Open Park") || !strings.Contains(p, "FUENTES CONSULTADAS:\nhttps://wearebombo.com/evento/x") ||
		strings.Contains(p, "%!") || !strings.Contains(p, "en Uruguay entre 2026-12-14 y 2027-02-12") {
		t.Fatalf("%s", p)
	}
}
