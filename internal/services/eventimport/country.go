package eventimport

import (
	"math"
	"strings"
	"time"
)

// Country is one of the countries the importer covers. events.country stores
// its Code (domain.CountryUruguay / domain.CountryArgentina).
type Country struct {
	Code     string // ISO alpha-2: "UY", "AR"
	Name     string // as written in search prompts and geocoder queries
	Currency string // ISO 4217 of a price written as plain "$"
	Zone     *time.Location
	// Regions split the web search: one query per region and month.
	Regions []string
	// Sellers lists the ticket sellers named in the search prompts.
	Sellers string
}

var (
	// Montevideo is the zone of Uruguayan events. Argentina has the same offset
	// today; each country keeps its own zone in case that changes.
	Montevideo  = mustLoad("America/Montevideo")
	BuenosAires = mustLoad("America/Argentina/Buenos_Aires")
	CountryUY   = Country{Code: "UY", Name: "Uruguay", Currency: "UYU", Zone: Montevideo, Regions: []string{
		"Montevideo",
		"Punta del Este y Maldonado",
		"el resto de Uruguay (Canelones, Colonia, Rocha, Paysandú, Salto, Florida, etc.)",
	}, Sellers: "Tickantel, Redtickets, Passline, Entraste, Venti, MiEntrada, Cobra Ticket, Sold Out, Eventbrite"}
	CountryAR = Country{Code: "AR", Name: "Argentina", Currency: "ARS", Zone: BuenosAires, Regions: []string{
		"la Ciudad de Buenos Aires (CABA) y el Gran Buenos Aires",
		"la Provincia de Buenos Aires y la costa atlántica (La Plata, Mar del Plata, Pinamar, Bahía Blanca)",
		"Córdoba, Rosario y Santa Fe",
		"el resto de Argentina (Mendoza, Neuquén, Bariloche, Salta, Tucumán, etc.)",
	}, Sellers: "Passline, Venti, Bombo, Sold Out, AllAccess, Ticketek, Eventbrite, Tu Entrada, LivePass"}

	// Countries are the countries every run covers, in this order.
	Countries = []Country{CountryUY, CountryAR}
)

// CountryByCode returns the country with that ISO code ("uy" works too).
func CountryByCode(code string) (Country, bool) {
	code = strings.ToUpper(strings.TrimSpace(code))
	for _, c := range Countries {
		if c.Code == code {
			return c, true
		}
	}
	return Country{}, false
}

// countryOrDefault is the event's country, Uruguay when it has none (events
// read before the importer covered Argentina).
func countryOrDefault(code string) Country {
	if c, ok := CountryByCode(code); ok {
		return c
	}
	return CountryUY
}

// Contains is a rough check that a point lies in the country.
func (c Country) Contains(lat, lng float64) bool {
	switch c.Code {
	case "UY":
		return InUruguay(lat, lng)
	case "AR":
		return InArgentina(lat, lng)
	}
	return false
}

// InUruguay is a rough sanity check, not a border: the country's bounding box
// minus the Río de la Plata corner, where the box covers Buenos Aires.
func InUruguay(lat, lng float64) bool {
	if lat < -35.1 || lat > -30.0 || lng < -58.5 || lng > -53.0 {
		return false
	}
	return !(lat < -34.2 && lng < -57.9)
}

// InArgentina is Argentina's bounding box without Uruguay and the south of
// Brazil. A rough check, not a border.
func InArgentina(lat, lng float64) bool {
	if lat < -55.2 || lat > -21.7 || lng < -73.7 || lng > -53.6 {
		return false
	}
	if InUruguay(lat, lng) {
		return false
	}
	if lat > -30.0 && lng > -55.5 { // south of Misiones, east of the Uruguay river: Brazil
		return lat > -27.9
	}
	return true
}

// The Uruguay river is a few km wide: Salto and Concordia, Paysandú and Colón
// fall in both boxes' reach. Where a page or the geocoder names the country,
// that wins over the coordinates (see LDEvent.CountryCode).

// CountryAt returns the country that contains the point, or nil.
func CountryAt(lat, lng float64) *Country {
	for i := range Countries {
		if Countries[i].Contains(lat, lng) {
			return &Countries[i]
		}
	}
	return nil
}

// countryFromName reads a country as JSON-LD or a geocoder writes it ("UY",
// "URY", "Uruguay", "Argentina", "AR", "ARG").
func countryFromName(raw string) *Country {
	switch normalize(raw) {
	case "uy", "ury", "uruguay", "republica oriental del uruguay":
		return &Countries[0]
	case "ar", "arg", "argentina", "republica argentina":
		return &Countries[1]
	}
	return nil
}

// distanceKm is the great-circle distance between two points.
func distanceKm(lat1, lng1, lat2, lng2 float64) float64 {
	const r = 6371.0
	rad := math.Pi / 180
	dLat, dLng := (lat2-lat1)*rad, (lng2-lng1)*rad
	a := math.Sin(dLat/2)*math.Sin(dLat/2) + math.Cos(lat1*rad)*math.Cos(lat2*rad)*math.Sin(dLng/2)*math.Sin(dLng/2)
	return 2 * r * math.Asin(math.Sqrt(a))
}

// departmentOf keeps a region only when it is a Uruguayan department.
func departmentOf(region string) string {
	key := normalize(strings.TrimPrefix(strings.TrimSpace(region), "Departamento de "))
	for _, d := range departments {
		if normalize(d) == key {
			return d
		}
	}
	return ""
}

var departments = []string{"Artigas", "Canelones", "Cerro Largo", "Colonia", "Durazno", "Flores", "Florida", "Lavalleja",
	"Maldonado", "Montevideo", "Paysandú", "Río Negro", "Rivera", "Rocha", "Salto", "San José", "Soriano", "Tacuarembó", "Treinta y Tres"}

// provinces are Argentina's 24 jurisdictions.
var provinces = []string{"Buenos Aires", "CABA", "Catamarca", "Chaco", "Chubut", "Córdoba", "Corrientes", "Entre Ríos",
	"Formosa", "Jujuy", "La Pampa", "La Rioja", "Mendoza", "Misiones", "Neuquén", "Río Negro", "Salta", "San Juan",
	"San Luis", "Santa Cruz", "Santa Fe", "Santiago del Estero", "Tierra del Fuego", "Tucumán"}

// provinceOf reads an Argentine province as sites and geocoders write it
// ("Provincia de Buenos Aires", "Ciudad Autónoma de Buenos Aires", "Cdad. Autónoma de Buenos Aires").
func provinceOf(region string) string {
	key := normalize(region)
	key = strings.TrimPrefix(key, "provincia de ")
	switch {
	case key == "":
		return ""
	case key == "caba" || strings.Contains(key, "autonoma de buenos aires") || key == "capital federal":
		return "CABA"
	}
	for _, p := range provinces {
		if normalize(p) == key {
			return p
		}
	}
	return ""
}

// obelisco is the centre of Buenos Aires, for the "CABA y GBA" zone.
const obeliscoLat, obeliscoLng = -34.6037, -58.3816

// argentineZones are the names the app's location filter uses for Argentine
// events (events.department), for cities that have their own. The key is the
// normalized city; several cities share a zone.
var argentineZones = map[string]string{
	"mar del plata": "Mar del Plata", "la plata": "La Plata", "rosario": "Rosario", "cordoba": "Córdoba",
	"mendoza": "Mendoza", "bariloche": "Bariloche", "san carlos de bariloche": "Bariloche",
	"neuquen": "Neuquén y Alto Valle", "cipolletti": "Neuquén y Alto Valle", "general roca": "Neuquén y Alto Valle",
	"plottier": "Neuquén y Alto Valle", "bahia blanca": "Bahía Blanca", "tandil": "Tandil", "necochea": "Necochea",
	"pinamar": "Pinamar", "carilo": "Pinamar", "salta": "Salta", "san salvador de jujuy": "Jujuy", "jujuy": "Jujuy",
	"san miguel de tucuman": "Tucumán", "tucuman": "Tucumán", "santa fe": "Santa Fe", "parana": "Paraná",
	"san juan": "San Juan", "san luis": "San Luis", "posadas": "Posadas", "corrientes": "Corrientes",
	"concordia": "Concordia", "trelew": "Trelew", "santa rosa": "Santa Rosa", "el bolson": "El Bolsón",
	"pergamino": "Pergamino", "san pedro": "San Pedro", "mercedes": "Mercedes", "caleta olivia": "Caleta Olivia",
	"santiago del estero": "Santiago del Estero", "catamarca": "Catamarca", "san fernando del valle de catamarca": "Catamarca",
	"villa carlos paz": "Córdoba", "villa gesell": "Villa Gesell", "ushuaia": "Ushuaia",
}

// zoneFor is the value stored in events.department: the Uruguayan department
// (Maldonado as "Punta del Este", see storedDepartment) or, in Argentina, the
// zone of the app's filter: "CABA y GBA" for the capital and its suburbs, the
// city for the others, the province when the city isn't known.
//
// address is only read when the city gives no zone, and only for known city
// names inside it.
//
// In Uruguay the department comes from the region, then the city or town
// (uruguayanTowns), then the address ("…, Departamento de Maldonado, Uruguay").
// In Argentina a point near a zone's city (zoneCenters) gets that zone when the
// city doesn't name one ("Chapadmalal" is Mar del Plata).
func zoneFor(country, region, city, address string, lat, lng float64, hasPoint bool) string {
	if country != "AR" {
		return firstNonEmpty(departmentOf(region), uruguayanDepartmentOf(city), departmentInAddress(address))
	}
	province := provinceOf(region)
	if province == "CABA" || normalize(city) == "caba" || strings.Contains(normalize(city), "autonoma de buenos aires") {
		return "CABA y GBA"
	}
	if hasPoint && distanceKm(lat, lng, obeliscoLat, obeliscoLng) <= 45 {
		return "CABA y GBA"
	}
	if z, ok := argentineZones[normalize(city)]; ok {
		return z
	}
	if hasPoint {
		if z := nearZone(lat, lng); z != "" {
			return z
		}
	}
	if city == "" {
		if z := cityFromAddress(address); z != "" {
			return z
		}
	}
	if province == "Buenos Aires" && !hasPoint {
		return "" // a town of the province we don't know: better no zone than a wrong one
	}
	return province
}
