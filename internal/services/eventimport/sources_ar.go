package eventimport

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Readers of the Argentine sites (checked on 2026-12-14, see DefaultSources).

// datedURLInWindow keeps a URL unless the date written in it (Sold Out:
// /eventos/<name>-2026-12-29, Eleven Flow: /events/<name>-20261216-xxxx) falls
// outside the window. URLs without a date are kept.
func datedURLInWindow(loc string, w Window) bool {
	var day time.Time
	if m := isoDateInURL.FindString(loc); m != "" {
		day, _ = time.Parse("2006-01-02", m)
	} else if m := compactDateInURL.FindStringSubmatch(loc); m != nil {
		day, _ = time.Parse("20060102", m[1])
	}
	if day.IsZero() {
		return true
	}
	return !day.Before(w.From.AddDate(0, 0, -1)) && !day.After(w.To)
}

var compactDateInURL = regexp.MustCompile(`-(20[0-9]{2}[01][0-9][0-3][0-9])-[a-z0-9]{4}$`)

// ListPageSource reads one or more pages that list a site's events, then the
// schema.org Event of each event page. Eleven Flow has an agenda of electronic
// parties per city; its sitemap mixes every kind of event.
type ListPageSource struct {
	Site      string
	Base      string
	Lists     []string       // paths of the list pages
	Link      *regexp.Regexp // event page paths inside a list page
	Filter    func(loc string, w Window) bool
	MaxPages  int
	Countries []string
	// Electronic is true when the site lists only electronic music. Eleven
	// Flow is not: its "fiestas electrónicas" agendas also carry graduation
	// parties, pop and salsa nights (December 2026 dry-run), so its events go
	// through the genre filter on their own words.
	Electronic bool
	Web        siteFetcher
}

func (s *ListPageSource) Name() string { return s.Site }

// Eleven Flow's agendas of electronic parties: the national one stops at 200
// parties, so the cities' too.
var (
	elevenFlowLists = []string{"/fiestas-electronicas-en-argentina", "/fiestas-electronicas-en-buenos-aires",
		"/fiestas-electronicas-en-cordoba", "/fiestas-electronicas-en-rosario", "/fiestas-electronicas-en-mendoza",
		"/fiestas-electronicas-en-mar-del-plata", "/fiestas-electronicas-en-la-plata", "/fiestas-electronicas-en-neuquen"}
	elevenFlowLink = regexp.MustCompile(`/events/[a-z0-9-]+-20[0-9]{6}-[a-z0-9]{4}\b`)
)

func (s *ListPageSource) List(ctx context.Context, w Window, known func(string) bool) ([]Listing, error) {
	var links []string
	listed := 0
	for _, path := range s.Lists {
		body, err := s.Web.Body(ctx, s.Base+path, 4<<20)
		if err != nil {
			log.Printf("%s: %s: %v", s.Site, path, err)
			continue
		}
		listed++
		for _, p := range s.Link.FindAllString(string(body), -1) {
			link := s.Base + p
			if !known(link) && (s.Filter == nil || s.Filter(link, w)) {
				links = append(links, link)
			}
		}
	}
	if listed == 0 {
		return nil, fmt.Errorf("%s: no se pudo leer ningún listado", s.Site)
	}
	return readListings(ctx, s.Site, uniqueURLs(links...), s.MaxPages, w, s.Web, func(page *Page) (Listing, bool) {
		l, ok := listingFromPage(s.Site, page, w, s.Countries...)
		l.Electronic = s.Electronic
		return l, ok
	})
}

// readListings reads up to max event pages and turns them into listings.
func readListings(ctx context.Context, site string, links []string, max int, w Window, web siteFetcher, read func(*Page) (Listing, bool)) ([]Listing, error) {
	if max <= 0 {
		max = 120
	}
	if len(links) > max {
		links = links[:max]
	}
	var out []Listing
	failed := 0
	for _, link := range links {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		page, err := web.Fetch(ctx, link)
		if err != nil {
			failed++
			log.Printf("%s: %s: %v", site, link, err)
			continue
		}
		if l, ok := read(page); ok {
			out = append(out, l)
		}
	}
	log.Printf("%s: %d páginas leídas, %d eventos en la ventana", site, len(links)-failed, len(out))
	if len(links) > 0 && failed == len(links) {
		return nil, fmt.Errorf("%s: no se pudo leer ninguna página de evento", site)
	}
	return out, nil
}

// BomboSource reads Bombo (wearebombo.com), which only sells electronic music.
// Its list of Argentine events is /eventos/ar; each event page has a
// MusicEvent in JSON-LD, but its location name is the city, so the venue comes
// from the list ("Lavalle 945 · CABA"). It has no robots.txt.
type BomboSource struct {
	Web      siteFetcher
	Base     string // https://wearebombo.com
	MaxPages int
}

func (b *BomboSource) Name() string { return "Bombo" }

var (
	bomboLink = regexp.MustCompile(`/evento/[a-z0-9-]+`)
	bomboCard = regexp.MustCompile(`"href":"(/evento/[a-z0-9-]+)"`)
	bomboChip = regexp.MustCompile(`sm:block","children":"([^"]+ · [^"]+)"`)
)

func (b *BomboSource) List(ctx context.Context, w Window, known func(string) bool) ([]Listing, error) {
	body, err := b.Web.Body(ctx, b.Base+"/eventos/ar", 4<<20)
	if err != nil {
		return nil, fmt.Errorf("Bombo: listado: %w", err)
	}
	places := bomboPlaces(string(body))
	var links []string
	for _, p := range bomboLink.FindAllString(string(body), -1) {
		if link := b.Base + p; !known(link) {
			links = append(links, link)
		}
	}
	return readListings(ctx, "Bombo", uniqueURLs(links...), b.MaxPages, w, b.Web, func(page *Page) (Listing, bool) {
		l, ok := listingFromPage("Bombo", page, w, CountryAR.Code)
		if !ok {
			return l, false
		}
		l.Electronic = true
		u, _ := url.Parse(page.FinalURL)
		if venue, city := places[u.Path][0], places[u.Path][1]; venue != "" {
			l.VenueName, l.City = venue, city
			if l.Place != nil {
				l.Place.City = city
				l.Place.Department = zoneFor("AR", "", city, "", l.Place.Lat, l.Place.Lng, true)
			}
		}
		return l, true
	})
}

// bomboPlaces maps each event path of Bombo's list to its venue and city, read
// from the card's "Venue · City" line.
func bomboPlaces(list string) map[string][2]string {
	data := strings.ReplaceAll(list, `\"`, `"`)
	out := map[string][2]string{}
	starts := bomboCard.FindAllStringSubmatchIndex(data, -1)
	for n, m := range starts {
		end := len(data)
		if n+1 < len(starts) {
			end = starts[n+1][0]
		}
		card := data[m[0]:min(end, m[0]+4000)]
		chip := bomboChip.FindStringSubmatch(card)
		if chip == nil {
			continue
		}
		text := clean(chip[1], 200)
		i := strings.LastIndex(text, " · ")
		out[data[m[2]:m[3]]] = [2]string{strings.TrimSpace(text[:i]), strings.TrimSpace(text[i+len(" · "):])}
	}
	return out
}
