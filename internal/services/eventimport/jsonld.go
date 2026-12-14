package eventimport

import (
	"encoding/json"
	"html"
	"strconv"
	"strings"
)

// LDEvent is a schema.org Event read from a page's JSON-LD. Ticket sellers
// (Entraste, Venti, MiEntrada) and agendaelectronica.uy publish one per event
// page, with the flyer, the date and the venue: reading it is plain code, no
// language model involved.
type LDEvent struct {
	Name        string
	StartDate   string
	EndDate     string
	Description string
	URL         string
	Status      string
	Images      []string
	Venue       string
	Street      string
	Locality    string
	Region      string
	Country     string
	Lat, Lng    *float64
	Performers  []string
	Price       *float64 // lowest price among the offers, if any
	Currency    string
}

// parseLD reads every event in one JSON-LD block.
func parseLD(raw string) []LDEvent {
	var v any
	if json.Unmarshal([]byte(strings.TrimSpace(raw)), &v) != nil {
		return nil
	}
	var out []LDEvent
	var walk func(any)
	walk = func(v any) {
		switch t := v.(type) {
		case []any:
			for _, x := range t {
				walk(x)
			}
		case map[string]any:
			if graph, ok := t["@graph"]; ok {
				walk(graph)
			}
			if isEventType(t["@type"]) {
				if ev := ldEvent(t); ev.Name != "" && ev.StartDate != "" {
					out = append(out, ev)
				}
			}
		}
	}
	walk(v)
	return out
}

func isEventType(v any) bool {
	var types []string
	switch t := v.(type) {
	case string:
		types = []string{t}
	case []any:
		for _, x := range t {
			if s, ok := x.(string); ok {
				types = append(types, s)
			}
		}
	}
	for _, t := range types {
		if strings.HasSuffix(t, "Event") || t == "Festival" {
			return true
		}
	}
	return false
}

func ldEvent(o map[string]any) LDEvent {
	ev := LDEvent{
		Name:        str(o["name"]),
		StartDate:   str(o["startDate"]),
		EndDate:     str(o["endDate"]),
		Description: str(o["description"]),
		URL:         str(o["url"]),
		Status:      str(o["eventStatus"]),
		Images:      ldImages(o["image"]),
	}
	if loc := firstObject(o["location"]); loc != nil {
		ev.Venue = str(loc["name"])
		switch addr := loc["address"].(type) {
		case string:
			ev.Street = addr
		case map[string]any:
			ev.Street = str(addr["streetAddress"])
			ev.Locality = str(addr["addressLocality"])
			ev.Region = str(addr["addressRegion"])
			ev.Country = countryName(addr["addressCountry"])
		}
		if geo, ok := loc["geo"].(map[string]any); ok {
			ev.Lat, ev.Lng = number(geo["latitude"]), number(geo["longitude"])
		}
	}
	for _, p := range objects(o["performer"]) {
		if name := strings.TrimSpace(str(p["name"])); name != "" {
			ev.Performers = append(ev.Performers, name)
		}
	}
	for _, offer := range objects(o["offers"]) {
		price := number(offer["lowPrice"])
		if price == nil {
			price = number(offer["price"])
		}
		if price != nil && *price > 0 && (ev.Price == nil || *price < *ev.Price) {
			ev.Price, ev.Currency = price, str(offer["priceCurrency"])
		}
	}
	return ev
}

// Cancelled reports whether the page marks the event as cancelled or postponed.
func (e LDEvent) Cancelled() bool {
	s := strings.ToLower(e.Status)
	return strings.Contains(s, "cancelled") || strings.Contains(s, "postponed")
}

// CountryCode says which country the page places the event in: "UY", "AR",
// "?" for another country, "" when it doesn't say. The country field wins,
// then the coordinates, then a region or address that can only be in one of
// the two (Río Negro, Colonia, Salto or Florida exist on both banks).
func (e LDEvent) CountryCode() string {
	if strings.TrimSpace(e.Country) != "" {
		if c := countryFromName(e.Country); c != nil {
			return c.Code
		}
		return "?"
	}
	if e.Lat != nil && e.Lng != nil && (*e.Lat != 0 || *e.Lng != 0) {
		if c := CountryAt(*e.Lat, *e.Lng); c != nil {
			return c.Code
		}
		return "?"
	}
	if d := departmentOf(e.Region); d != "" && !ambiguousRegion[normalize(d)] {
		return "UY"
	}
	if p := provinceOf(e.Region); p != "" && !ambiguousRegion[normalize(p)] {
		return "AR"
	}
	// "Ruta 11, B7600 Mar del Plata, Provincia de Buenos Aires, Argentina"
	words := " " + normalize(e.Street+" "+e.Locality) + " "
	switch {
	case strings.HasSuffix(words, " argentina "):
		return "AR"
	case strings.HasSuffix(words, " uruguay "):
		return "UY"
	}
	return ""
}

// ambiguousRegion are names of a Uruguayan department that are also an
// Argentine province, town or neighbourhood.
var ambiguousRegion = map[string]bool{"colonia": true, "rio negro": true, "san jose": true, "florida": true,
	"rivera": true, "salto": true, "artigas": true, "flores": true}

// str reads a JSON-LD text. Some sites escape HTML twice ("Miguelete &amp;
// Piedra Alta"), so entities are decoded.
func str(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(html.UnescapeString(t))
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	}
	return ""
}

func number(v any) *float64 {
	switch t := v.(type) {
	case float64:
		return &t
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(t), 64); err == nil {
			return &f
		}
	}
	return nil
}

func countryName(v any) string {
	if o, ok := v.(map[string]any); ok {
		return str(o["name"])
	}
	return str(v)
}

func objects(v any) []map[string]any {
	switch t := v.(type) {
	case map[string]any:
		return []map[string]any{t}
	case []any:
		var out []map[string]any
		for _, x := range t {
			if o, ok := x.(map[string]any); ok {
				out = append(out, o)
			}
		}
		return out
	}
	return nil
}

func firstObject(v any) map[string]any {
	if list := objects(v); len(list) > 0 {
		return list[0]
	}
	return nil
}

func ldImages(v any) []string {
	var out []string
	switch t := v.(type) {
	case string:
		out = append(out, t)
	case map[string]any:
		out = append(out, str(t["url"]))
	case []any:
		for _, x := range t {
			out = append(out, ldImages(x)...)
		}
	}
	return nonEmptyAll(out)
}

func nonEmptyAll(list []string) []string {
	var out []string
	for _, s := range list {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}
