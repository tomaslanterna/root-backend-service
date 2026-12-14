package eventimport

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// GeoQuery is what is known of where an event is.
type GeoQuery struct {
	Venue, Address, City string
	Region               string // department (Uruguay) or province (Argentina), if known
	Country              Country
}

// Geocoder resolves a venue to coordinates inside the query's country.
type Geocoder interface {
	Geocode(ctx context.Context, q GeoQuery) (*Place, error)
}

// ReverseGeocoder names the city and the department or province of a point,
// for a site that gives coordinates but not where they are.
type ReverseGeocoder interface {
	Reverse(ctx context.Context, lat, lng float64, country Country) (*Place, error)
}

// Nominatim geocodes with OpenStreetMap. Its usage policy allows one request
// per second and requires an identifying User-Agent, so calls are spaced and
// answers cached for the whole run.
type Nominatim struct {
	BaseURL string
	Client  *http.Client
	mu      sync.Mutex
	last    time.Time
	cache   map[string][]byte // answers by query
}

func NewNominatim() *Nominatim {
	return &Nominatim{
		BaseURL: "https://nominatim.openstreetmap.org",
		Client:  &http.Client{Timeout: 15 * time.Second},
		cache:   map[string][]byte{},
	}
}

type nominatimResult struct {
	Lat     string `json:"lat"`
	Lon     string `json:"lon"`
	Address struct {
		State        string `json:"state"`
		Region       string `json:"region"`
		City         string `json:"city"`
		Town         string `json:"town"`
		Village      string `json:"village"`
		Municipality string `json:"municipality"`
		Suburb       string `json:"suburb"`
	} `json:"address"`
}

// Geocode asks OpenStreetMap with the most precise query first: the address
// with city, region and country; then the venue's name with them. Every query
// names the country and is restricted to it (countrycodes), and an answer
// outside the country, or in another province than the one the page gives, is
// not used.
func (n *Nominatim) Geocode(ctx context.Context, q GeoQuery) (*Place, error) {
	country := q.Country
	if country.Code == "" {
		country = CountryUY
	}
	region := q.Region
	if country.Code == "AR" {
		region = firstNonEmpty(provinceOf(q.Region), q.Region)
		if region == "CABA" {
			region = "Ciudad Autónoma de Buenos Aires"
		}
	}
	var queries []string
	if q.Address != "" {
		queries = append(queries, join(q.Address, q.City, region, country.Name))
	}
	queries = append(queries, join(q.Venue, q.City, region, country.Name))
	if q.City != "" || region != "" {
		queries = append(queries, join(q.Venue, country.Name))
	}
	for _, query := range uniqueURLs(queries...) {
		place, err := n.lookup(ctx, query, country)
		if err != nil {
			return nil, err
		}
		if place == nil {
			continue
		}
		if !sameRegion(country.Code, q.Region, place.region) {
			log.Printf("geocodificando %q: %q cae en %q, no en %q; se ignora", q.Venue, query, place.region, q.Region)
			continue
		}
		p := place.Place
		p.Department = zoneFor(country.Code, place.region, firstNonEmpty(p.City, q.City), q.Address, p.Lat, p.Lng, true)
		return &p, nil
	}
	return nil, nil
}

// Reverse asks OpenStreetMap which town and department or province a point
// is in. nil when the point is outside the country.
func (n *Nominatim) Reverse(ctx context.Context, lat, lng float64, country Country) (*Place, error) {
	params := url.Values{"lat": {strconv.FormatFloat(lat, 'f', 6, 64)}, "lon": {strconv.FormatFloat(lng, 'f', 6, 64)},
		"format": {"jsonv2"}, "addressdetails": {"1"}, "zoom": {"14"}, "accept-language": {"es"}}
	body, err := n.get(ctx, "reverse|"+params.Encode(), "/reverse?"+params.Encode())
	if err != nil || body == nil {
		return nil, err
	}
	place := parseNominatim(append(append([]byte("["), body...), ']'), country)
	if place == nil {
		return nil, nil
	}
	p := place.Place
	p.Department = zoneFor(country.Code, place.region, p.City, "", p.Lat, p.Lng, true)
	return &p, nil
}

// sameRegion is false only when both name a department or province and they differ.
func sameRegion(country, want, got string) bool {
	if country == "AR" {
		a, b := provinceOf(want), provinceOf(got)
		// "Buenos Aires" in a page is as often the city as the province.
		metro := map[string]bool{"CABA": true, "Buenos Aires": true}
		return a == "" || b == "" || a == b || (metro[a] && metro[b])
	}
	a, b := departmentOf(want), departmentOf(got)
	return a == "" || b == "" || a == b
}

func join(parts ...string) string {
	var out []string
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			out = append(out, strings.TrimSpace(p))
		}
	}
	return strings.Join(out, ", ")
}

// geoResult is a geocoder answer with the region it gave.
type geoResult struct {
	Place
	region string // state as OpenStreetMap names it
}

func (n *Nominatim) lookup(ctx context.Context, query string, country Country) (*geoResult, error) {
	params := url.Values{"q": {query}, "format": {"jsonv2"}, "addressdetails": {"1"}, "countrycodes": {strings.ToLower(country.Code)}, "limit": {"1"}, "accept-language": {"es"}}
	body, err := n.get(ctx, country.Code+"|"+query, "/search?"+params.Encode())
	if err != nil || body == nil {
		return nil, err
	}
	return parseNominatim(body, country), nil
}

// get fetches a Nominatim answer, one request a second, cached for the run.
func (n *Nominatim) get(ctx context.Context, key, path string) ([]byte, error) {
	n.mu.Lock()
	if body, ok := n.cache[key]; ok {
		n.mu.Unlock()
		return body, nil
	}
	if wait := time.Second + 100*time.Millisecond - time.Since(n.last); wait > 0 {
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			n.mu.Unlock()
			return nil, ctx.Err()
		}
	}
	n.last = time.Now()
	n.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, n.BaseURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", UserAgent)
	resp, err := n.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("nominatim respondió %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	n.cache[key] = body
	n.mu.Unlock()
	return body, nil
}

// parseNominatim returns the first result if it lies inside the country.
func parseNominatim(body []byte, country Country) *geoResult {
	var results []nominatimResult
	if json.Unmarshal(body, &results) != nil || len(results) == 0 {
		return nil
	}
	r := results[0]
	lat, err1 := strconv.ParseFloat(r.Lat, 64)
	lng, err2 := strconv.ParseFloat(r.Lon, 64)
	if err1 != nil || err2 != nil || !country.Contains(lat, lng) {
		return nil
	}
	a := r.Address
	state := strings.TrimSpace(strings.TrimPrefix(firstNonEmpty(a.State, a.Region), "Departamento de "))
	return &geoResult{
		Place:  Place{Lat: lat, Lng: lng, Department: departmentOf(state), City: firstNonEmpty(a.City, a.Town, a.Village, a.Municipality, a.Suburb)},
		region: state,
	}
}
