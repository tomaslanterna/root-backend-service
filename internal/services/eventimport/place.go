package eventimport

import (
	"regexp"
	"strings"
)

// Where an event is: the helpers that read a venue, a town or an address and
// keep the importer from placing an event in the wrong spot.

// uruguayanTowns maps towns and neighbourhoods that pages write as the city to
// their department (the key is normalized).
var uruguayanTowns = map[string]string{
	"punta del este": "Maldonado", "la barra": "Maldonado", "jose ignacio": "Maldonado", "manantiales": "Maldonado",
	"piriapolis": "Maldonado", "san carlos": "Maldonado", "pan de azucar": "Maldonado", "punta ballena": "Maldonado",
	"la juanita": "Maldonado", "el chorro": "Maldonado", "balneario buenos aires": "Maldonado",
	"carrasco": "Montevideo", "pocitos": "Montevideo", "ciudad vieja": "Montevideo", "cordon": "Montevideo",
	"punta carretas": "Montevideo", "malvin": "Montevideo", "buceo": "Montevideo", "prado": "Montevideo",
	"ciudad de la costa": "Canelones", "atlantida": "Canelones", "pando": "Canelones", "las piedras": "Canelones",
	"la floresta": "Canelones", "salinas": "Canelones", "solymar": "Canelones", "el pinar": "Canelones",
	"parque del plata": "Canelones", "lagomar": "Canelones", "barra de carrasco": "Canelones",
	"la paloma": "Rocha", "punta del diablo": "Rocha", "cabo polonio": "Rocha", "la pedrera": "Rocha",
	"aguas dulces": "Rocha", "chuy": "Rocha", "barra de valizas": "Rocha", "valizas": "Rocha",
	"colonia del sacramento": "Colonia", "carmelo": "Colonia", "nueva helvecia": "Colonia",
	"minas": "Lavalleja", "fray bentos": "Río Negro", "melo": "Cerro Largo", "trinidad": "Flores",
	"san jose de mayo": "San José",
}

// uruguayanDepartmentOf reads a city, town or department name.
func uruguayanDepartmentOf(city string) string {
	if d := departmentOf(city); d != "" {
		return d
	}
	return uruguayanTowns[normalize(city)]
}

// departmentInAddress finds the department in a one-line Uruguayan address
// ("Parada 12 / Playa Brava, 20100 Punta del Este, Departamento de Maldonado, Uruguay").
func departmentInAddress(address string) string {
	for _, part := range addressParts(address) {
		if d := uruguayanDepartmentOf(part); d != "" {
			return d
		}
	}
	return ""
}

// zoneCenter is the middle of an Argentine zone of the app's filter, with how
// far from it a venue still belongs to it.
type zoneCenter struct {
	zone     string
	lat, lng float64
	km       float64
}

var zoneCenters = []zoneCenter{
	{"La Plata", -34.9214, -57.9545, 20}, {"Mar del Plata", -38.0055, -57.5426, 30},
	{"Rosario", -32.9442, -60.6505, 25}, {"Córdoba", -31.4201, -64.1888, 40},
	{"Mendoza", -32.8895, -68.8458, 35}, {"Bariloche", -41.1335, -71.3103, 30},
	{"Neuquén y Alto Valle", -38.9516, -68.0591, 60}, {"Pinamar", -37.1099, -56.8615, 10},
	{"Villa Gesell", -37.2636, -56.9733, 10}, {"Bahía Blanca", -38.7196, -62.2724, 25},
	{"Tandil", -37.3217, -59.1332, 20}, {"Necochea", -38.5545, -58.7396, 15},
	{"Salta", -24.7821, -65.4232, 25}, {"Jujuy", -24.1858, -65.2995, 20},
	{"Tucumán", -26.8083, -65.2176, 25}, {"Santa Fe", -31.6333, -60.7000, 15},
	{"Paraná", -31.7333, -60.5297, 12}, {"San Juan", -31.5375, -68.5364, 20},
}

// nearZone is the zone whose centre is nearest to the point, among those it is
// close enough to; "" when none.
func nearZone(lat, lng float64) string {
	best, bestKm := "", 0.0
	for _, z := range zoneCenters {
		if d := distanceKm(lat, lng, z.lat, z.lng); d <= z.km && (best == "" || d < bestKm) {
			best, bestKm = z.zone, d
		}
	}
	return best
}

// centerOf is the centre of a zone, if the zone has one.
func centerOf(zone string) (zoneCenter, bool) {
	if zone == "CABA y GBA" {
		return zoneCenter{zone, obeliscoLat, obeliscoLng, 45}, true
	}
	for _, z := range zoneCenters {
		if z.zone == zone {
			return z, true
		}
	}
	return zoneCenter{}, false
}

var postalCode = regexp.MustCompile(`^(?i)[a-z]?\d{4}[a-z]{0,3}\s+`)

// addressParts are the parts of a one-line address that can name a place:
// postal codes are dropped ("B7600 Mar del Plata" is "Mar del Plata") and
// parts with a number or a street word are skipped, because streets are named
// after cities ("Av. Córdoba 5000", "Santa Fe 1234", "Calle Mendoza").
func addressParts(address string) []string {
	var out []string
	for _, part := range strings.Split(address, ",") {
		part = postalCode.ReplaceAllString(strings.TrimSpace(part), "")
		if part == "" || strings.ContainsAny(part, "0123456789") {
			continue
		}
		words := strings.Fields(normalize(part))
		if len(words) > 0 && streetWords[words[0]] {
			continue
		}
		out = append(out, part)
	}
	return out
}

var streetWords = map[string]bool{"av": true, "avda": true, "avenida": true, "calle": true, "bv": true, "bvar": true,
	"boulevard": true, "bulevar": true, "pasaje": true, "pje": true, "ruta": true, "diagonal": true, "diag": true,
	"camino": true, "rambla": true, "costanera": true, "esquina": true, "esq": true, "entre": true}

// cityFromAddress is the zone of the app's filter named by a whole part of a
// one-line Argentine address ("Ruta 11 Alfar, B7600 Mar del Plata, Provincia
// de Buenos Aires, Argentina" is Mar del Plata); never a street.
func cityFromAddress(address string) string {
	parts := addressParts(address)
	for _, part := range parts {
		if provinceOf(part) == "CABA" {
			return "CABA y GBA" // "Corrientes, CABA" is the avenue
		}
	}
	for _, part := range parts {
		if z, ok := argentineZones[normalize(part)]; ok {
			return z
		}
	}
	return ""
}

// unconfirmedVenue reports whether a venue name says the place isn't known
// yet ("TBA", "Secret location", "A confirmar") or names only a city or a
// country. Such an event can't be placed: the site's coordinates are a
// placeholder (Sold Out gives the same Salta address for every "TBA"), a
// venue of that name elsewhere is another place, and the geocoder finds
// anything called "secret".
func unconfirmedVenue(name string) bool {
	n := " " + normalize(name) + " "
	for _, w := range []string{" tba ", " tbc ", " tbd ", " a confirmar ", " por confirmar ", " a definir ", " a anunciar ",
		" proximamente ", " secreta ", " secreto ", " secret location ", " secret spot ", " secret place ", " ubicacion secreta ", " locacion secreta ",
		" lugar secreto ", " location secreta ", " lugar a confirmar ", " sede a confirmar "} {
		if strings.Contains(n, w) {
			return true
		}
	}
	key := strings.TrimSpace(n)
	if key == "" || countryFromName(key) != nil || provinceOf(key) != "" || departmentOf(key) != "" {
		return true
	}
	_, zone := argentineZones[key]
	_, town := uruguayanTowns[key]
	return zone || town || key == "caba" || key == "buenos aires" || key == "argentina" || key == "uruguay"
}

// sameZone compares two zones as stored ("Maldonado" is "Punta del Este");
// an empty zone agrees with anything.
func sameZone(a, b string) bool {
	return a == "" || b == "" || storedDepartment(a) == storedDepartment(b)
}

// zoneProvinces are the provinces each zone of the app's filter lies in.
var zoneProvinces = map[string][]string{
	"CABA y GBA": {"CABA", "Buenos Aires"}, "La Plata": {"Buenos Aires"}, "Mar del Plata": {"Buenos Aires"},
	"Pinamar": {"Buenos Aires"}, "Villa Gesell": {"Buenos Aires"}, "Bahía Blanca": {"Buenos Aires"},
	"Tandil": {"Buenos Aires"}, "Necochea": {"Buenos Aires"}, "Pergamino": {"Buenos Aires"}, "San Pedro": {"Buenos Aires"},
	"Mercedes": {"Buenos Aires"}, "Rosario": {"Santa Fe"}, "Santa Fe": {"Santa Fe"}, "Córdoba": {"Córdoba"},
	"Mendoza": {"Mendoza"}, "Bariloche": {"Río Negro"}, "El Bolsón": {"Río Negro"},
	"Neuquén y Alto Valle": {"Neuquén", "Río Negro"}, "Salta": {"Salta"}, "Jujuy": {"Jujuy"}, "Tucumán": {"Tucumán"},
	"Paraná": {"Entre Ríos"}, "Concordia": {"Entre Ríos"}, "San Juan": {"San Juan"}, "San Luis": {"San Luis"},
	"Posadas": {"Misiones"}, "Corrientes": {"Corrientes"}, "Trelew": {"Chubut"}, "Santa Rosa": {"La Pampa"},
	"Caleta Olivia": {"Santa Cruz"}, "Santiago del Estero": {"Santiago del Estero"}, "Catamarca": {"Catamarca"},
	"Ushuaia": {"Tierra del Fuego"},
}

// pointFits reports whether a point agrees with where the event's own page
// says it is.
//
//   - Uruguay: the department of the page (region, town or address) and the
//     point's must be the same; Montevideo and Canelones count as one, because
//     pages say "Montevideo" for the whole metropolitan area.
//   - Argentina: when the page's city (or address) names a zone with a centre,
//     the point must be near it. Otherwise only the province is compared: a
//     province shares its name with its capital ("Mendoza" may be San Rafael).
//
// A zone that isn't known on either side agrees with anything.
func pointFits(country string, ev Event, p Place) bool {
	if country != "AR" {
		text := zoneFor(country, ev.Region, ev.City, ev.Address, 0, 0, false)
		if sameZone(text, p.Department) {
			return true
		}
		metro := map[string]bool{"Montevideo": true, "Canelones": true}
		return metro[text] && metro[p.Department]
	}
	if cityZone := zoneFor("AR", "", ev.City, ev.Address, 0, 0, false); cityZone != "" {
		if c, ok := centerOf(cityZone); ok {
			return distanceKm(p.Lat, p.Lng, c.lat, c.lng) <= 1.5*c.km
		}
	}
	province := provinceOf(ev.Region)
	if province == "" || p.Department == "" {
		return true
	}
	if province == "CABA" {
		province = "Buenos Aires" // a "CABA" page and a point in the suburbs: the same metropolis
	}
	provinces := zoneProvinces[p.Department]
	if provinces == nil {
		provinces = []string{provinceOf(p.Department)} // the zone is a province
	}
	for _, pr := range provinces {
		if pr == province || (pr == "CABA" && province == "Buenos Aires") {
			return true
		}
	}
	return false
}

var venueSeparators = regexp.MustCompile(`\s+(?:/|\||-|–|·)\s+`)

// venueNames lists the ways to look a venue up, best first: the name as
// written, the name without what's in parentheses, what comes before a " / ",
// " | " or " - ", and the parenthetical. Web search writes "Archi Club (Archi
// Open Air)", "UFO Point / UFO Pinamar" or "Brew House | Comodoro Rivadavia".
// What follows a separator is left out: it is usually a neighbourhood or a
// city ("Club X - Palermo"), and geocoding it would put the event at its centre.
func venueNames(name string) []string {
	name = strings.TrimSpace(name)
	var out []string
	add := func(n string) {
		n = strings.TrimSpace(n)
		if len([]rune(n)) < 3 || unconfirmedVenue(n) {
			return
		}
		for _, o := range out {
			if normalize(o) == normalize(n) {
				return
			}
		}
		out = append(out, n)
	}
	add(name)
	base, inner := name, ""
	if i := strings.Index(name, "("); i > 0 {
		base = name[:i]
		inner = strings.TrimSuffix(name[i+1:], ")")
		add(base)
	}
	add(venueSeparators.Split(base, 2)[0])
	if inner != "" {
		add(inner)
	}
	return out
}
