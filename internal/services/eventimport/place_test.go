package eventimport

import (
	"context"
	"strings"
	"testing"
)

func TestCityFromAddressSkipsStreetsNamedAfterCities(t *testing.T) {
	for address, want := range map[string]string{
		"Av. Córdoba 5000, CABA":     "CABA y GBA",
		"Santa Fe 1234, Palermo":     "",
		"Calle Mendoza 200, Rosario": "Rosario",
		"Corrientes, CABA":           "CABA y GBA", // the avenue, in CABA
		"Corrientes, Argentina":      "Corrientes", // the city
		"Ruta 11 Alfar, B7600 Mar del Plata, Provincia de Buenos Aires, Argentina": "Mar del Plata",
		"Bv. Oroño 1200, S2000 Rosario, Santa Fe":                                  "Rosario",
	} {
		if got := cityFromAddress(address); got != want {
			t.Errorf("%q: %q, want %q", address, got, want)
		}
	}
}

func TestZoneForReadsUruguayanTownsAndAddresses(t *testing.T) {
	for _, tc := range []struct{ region, city, address, want string }{
		// Sold Out's HUGEL page: no region, no city, the department in the address.
		{"", "", "Dirección cercana: Parada 12 / Playa Brava, 10, 20100 Punta del Este, Departamento de Maldonado, Uruguay", "Maldonado"},
		{"", "La Barra", "", "Maldonado"},
		{"", "Ciudad de la Costa", "", "Canelones"},
		{"Rocha", "Montevideo", "", "Rocha"}, // the region wins
		{"", "", "Av. Italia 3000", ""},
	} {
		if got := zoneFor("UY", tc.region, tc.city, tc.address, 0, 0, false); got != tc.want {
			t.Errorf("%+v: %q", tc, got)
		}
	}
}

func TestZoneForPlacesArgentinePointsNearAZoneCity(t *testing.T) {
	for _, tc := range []struct {
		name, region, city string
		lat, lng           float64
		want               string
	}{
		{"Chapadmalal is Mar del Plata", "Buenos Aires", "Chapadmalal", -38.17572, -57.64745, "Mar del Plata"},
		{"next to Cipolletti is the Alto Valle", "Río Negro", "", -38.97539, -67.91320, "Neuquén y Alto Valle"},
		{"Potrerillos is Mendoza", "Mendoza", "Potrerillos", -32.96144, -69.18993, "Mendoza"},
		{"a CABA venue on Av. Córdoba", "", "Córdoba", -34.59722, -58.43494, "CABA y GBA"},
		{"Campana: only the province", "Buenos Aires", "Campana", -34.29531, -58.88356, "Buenos Aires"},
	} {
		if got := zoneFor("AR", tc.region, tc.city, "", tc.lat, tc.lng, true); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestUnconfirmedVenue(t *testing.T) {
	for name, want := range map[string]bool{
		"TBA": true, "TBA, Buenos Aires": true, "Secret location": true, "Ubicación Secreta - Constitución": true,
		"Locación secreta": true, "A confirmar": true, "Punta del Este": true, "Montevideo": true, "Uruguay": true,
		"Mar del Plata": true, "CABA": true,
		"Niceto Club": false, "Open Park": false, "Barracas": false, "Oasis Open Air, CABA": false, "Parada 12 playa brava": false,
	} {
		if got := unconfirmedVenue(name); got != want {
			t.Errorf("%q: %v", name, got)
		}
	}
}

// placeGeocoder answers every query with the same place and records them.
type placeGeocoder struct {
	place   *Place
	reverse *Place
	asked   []GeoQuery
}

func (g *placeGeocoder) Geocode(_ context.Context, q GeoQuery) (*Place, error) {
	g.asked = append(g.asked, q)
	return g.place, nil
}

func (g *placeGeocoder) Reverse(context.Context, float64, float64, Country) (*Place, error) {
	return g.reverse, nil
}

func TestLocate(t *testing.T) {
	laPlata := &Place{Lat: -34.9205, Lng: -57.9536, City: "La Plata", Department: "La Plata"}
	ctx := context.Background()

	t.Run("the site's point far from the page's city is not used", func(t *testing.T) {
		g := &placeGeocoder{place: laPlata}
		imp := &Importer{Geocoder: g}
		salta := &Place{Lat: -24.7888883, Lng: -65.4103854, City: "Salta"}
		got := imp.locate(ctx, Event{Title: "EMI GALVAN", VenueName: "Club X", City: "La Plata", Country: "AR"}, salta, nil, CountryAR)
		if got == nil || got.Department != "La Plata" || len(g.asked) != 1 {
			t.Fatalf("%+v %+v", got, g.asked)
		}
	})

	t.Run("a venue of the same name in another city is not reused", func(t *testing.T) {
		g := &placeGeocoder{place: laPlata}
		imp := &Importer{Geocoder: g}
		venues := map[string]KnownVenue{venueKey("AR", "Rooftop"): {Lat: -31.42, Lng: -64.19, City: "Córdoba", Department: "Córdoba"}}
		got := imp.locate(ctx, Event{Title: "Sunset", VenueName: "Rooftop", City: "La Plata", Country: "AR"}, nil, venues, CountryAR)
		if got == nil || got.Department != "La Plata" {
			t.Fatalf("%+v", got)
		}
	})

	t.Run("the same venue in the same city is reused without asking", func(t *testing.T) {
		g := &placeGeocoder{}
		imp := &Importer{Geocoder: g}
		venues := map[string]KnownVenue{venueKey("UY", "Open Park"): {Lat: -34.917, Lng: -54.86, City: "Punta del Este", Department: "Punta del Este"}}
		got := imp.locate(ctx, Event{Title: "Key", VenueName: "Open Park", City: "Punta del Este", Country: "UY"}, nil, venues, CountryUY)
		if got == nil || got.Department != "Punta del Este" || len(g.asked) != 0 {
			t.Fatalf("%+v %+v", got, g.asked)
		}
	})

	t.Run("a verified venue wins over the coordinates of the site", func(t *testing.T) {
		imp := &Importer{Geocoder: &placeGeocoder{}}
		cipriani := KnownVenue{ID: "venue-1", Lat: -34.9429949, Lng: -54.9168433, City: "Punta del Este", Department: "Punta del Este"}
		venues := map[string]KnownVenue{venueKey("UY", "Cipriani"): cipriani}
		site := &Place{Lat: -34.9311, Lng: -54.9203, City: "Punta del Este", Department: "Maldonado"}
		ev := Event{Title: "ANOTR", VenueName: "CIPRIANI", City: "Punta del Este", Country: "UY"}
		if got := imp.locate(ctx, ev, site, venues, CountryUY); got == nil || got.Lat != cipriani.Lat || got.VenueID != "venue-1" {
			t.Fatalf("%+v", got)
		}
		// Un lugar conocido solo por otro evento no le gana a la página.
		cipriani.ID = ""
		venues[venueKey("UY", "Cipriani")] = cipriani
		if got := imp.locate(ctx, ev, site, venues, CountryUY); got == nil || got.Lat != site.Lat || got.VenueID != "" {
			t.Fatalf("%+v", got)
		}
		// Ni un verificado que se llama igual en otra zona.
		cipriani.ID = "venue-1"
		venues[venueKey("UY", "Cipriani")] = cipriani
		ev.City = "Montevideo"
		mvd := &Place{Lat: -34.91, Lng: -56.17, City: "Montevideo", Department: "Montevideo"}
		if got := imp.locate(ctx, ev, mvd, venues, CountryUY); got == nil || got.Lat != mvd.Lat || got.VenueID != "" {
			t.Fatalf("%+v", got)
		}
	})

	t.Run("a point without zone is completed by reverse geocoding", func(t *testing.T) {
		g := &placeGeocoder{reverse: &Place{City: "Fernández Oro", Department: "Neuquén y Alto Valle"}}
		imp := &Importer{Geocoder: g}
		site := &Place{Lat: -38.97539, Lng: -67.91320}
		got := imp.locate(ctx, Event{Title: "VISION 10 AÑOS", VenueName: "Complejo La Masia", Country: "AR"}, site, nil, CountryAR)
		if got == nil || got.City != "Fernández Oro" || got.Department != "Neuquén y Alto Valle" {
			t.Fatalf("%+v", got)
		}
	})

	t.Run("a Montevideo page and a venue in Canelones agree", func(t *testing.T) {
		imp := &Importer{Geocoder: &placeGeocoder{}}
		site := &Place{Lat: -34.85, Lng: -55.98, City: "Ciudad de la Costa", Department: "Canelones"}
		if got := imp.locate(ctx, Event{Title: "x", VenueName: "Club", City: "Montevideo", Country: "UY"}, site, nil, CountryUY); got == nil {
			t.Fatal("dropped")
		}
	})
}

func TestImporterSkipsUnconfirmedVenues(t *testing.T) {
	c := goodCandidate()
	c.VenueName = "TBA"
	store := &fakeStore{}
	imp, _ := newImporter([]Candidate{c}, store, goodPages(), &Place{Lat: -34.9, Lng: -56.16, City: "Montevideo", Department: "Montevideo"}, Options{})
	results, err := imp.Run(context.Background(), window)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Created || !strings.Contains(results[0].Reason, "lugar sin confirmar") {
		t.Fatalf("%+v", results)
	}
}

func TestPointFits(t *testing.T) {
	for _, tc := range []struct {
		name    string
		country string
		ev      Event
		p       Place
		want    bool
	}{
		{"Neuquén province and the Alto Valle zone", "AR", Event{Region: "Neuquén"}, Place{Lat: -38.83, Lng: -68.12, Department: "Neuquén y Alto Valle"}, true},
		{"'Mendoza' the province, San Rafael the town", "AR", Event{Region: "Mendoza"}, Place{Lat: -34.62, Lng: -68.42}, true},
		{"Tierra del Fuego page, point in Tucumán", "AR", Event{Region: "Tierra del Fuego"}, Place{Lat: -26.83, Lng: -65.23, Department: "Tucumán"}, false},
		{"La Plata page, Salta placeholder", "AR", Event{City: "La Plata"}, Place{Lat: -24.79, Lng: -65.41, Department: "Salta"}, false},
		{"CABA page, point in the suburbs", "AR", Event{Region: "CABA"}, Place{Lat: -34.43, Lng: -58.58, Department: "CABA y GBA"}, true},
		{"Mar del Plata page, Chapadmalal", "AR", Event{City: "Mar del Plata"}, Place{Lat: -38.18, Lng: -57.65, Department: "Mar del Plata"}, true},
		{"Maldonado page, Rocha point", "UY", Event{Region: "Maldonado"}, Place{Department: "Rocha"}, false},
		{"Punta del Este town, stored department", "UY", Event{City: "Punta del Este"}, Place{Department: "Punta del Este"}, true},
		{"Montevideo page, Canelones point", "UY", Event{City: "Montevideo"}, Place{Department: "Canelones"}, true},
	} {
		if got := pointFits(tc.country, tc.ev, tc.p); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

func TestVenueNames(t *testing.T) {
	for in, want := range map[string]string{
		"Archi Club (Archi Open Air)":     "Archi Club (Archi Open Air)|Archi Club|Archi Open Air",
		"UFO Point / UFO Pinamar":         "UFO Point / UFO Pinamar|UFO Point",
		"Brew House | Comodoro Rivadavia": "Brew House | Comodoro Rivadavia|Brew House",
		"Club X - Palermo":                "Club X - Palermo|Club X",
		"Crobar":                          "Crobar",
		"Casablanca by Cipriani":          "Casablanca by Cipriani",
	} {
		if got := strings.Join(venueNames(in), "|"); got != want {
			t.Errorf("%q: %q, se esperaba %q", in, got, want)
		}
	}
}

func TestLocateTriesTheVenueWithoutItsAside(t *testing.T) {
	venues := map[string]KnownVenue{venueKey("AR", "Archi Club"): {Lat: -34.54856, Lng: -58.43051, City: "CABA", Department: "CABA y GBA"}}
	imp := &Importer{Geocoder: &placeGeocoder{}}
	got := imp.locate(context.Background(), Event{Title: "ARCHI NYE", VenueName: "Archi Club (Archi Open Air)", Region: "Buenos Aires"}, nil, venues, CountryAR)
	if got == nil || got.Lat != -34.54856 {
		t.Fatalf("%+v", got)
	}
}

func TestSameRegionTakesBuenosAiresForTheCity(t *testing.T) {
	if !sameRegion("AR", "Buenos Aires", "Ciudad Autónoma de Buenos Aires") || sameRegion("AR", "Córdoba", "Ciudad Autónoma de Buenos Aires") {
		t.Fatal("sameRegion")
	}
}
