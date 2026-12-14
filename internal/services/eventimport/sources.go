package eventimport

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Listing is an event read by code from a page about it (a ticket seller's
// event page or agendaelectronica.uy): the page itself is the evidence, so it
// doesn't need the checks applied to what a language model suggests.
type Listing struct {
	Event
	Page       *Page
	Place      *Place // when the page gives coordinates inside the event's country
	Category   string // the site's own category ("Fiestas"), to tell parties from plays
	Electronic bool   // the site only lists electronic music, no need to classify
	Site       string
}

// Source lists the upcoming events of one site. known reports URLs already
// stored as an event's source_url or ticket_url, which are not read again.
type Source interface {
	Name() string
	List(ctx context.Context, w Window, known func(string) bool) ([]Listing, error)
}

// siteFetcher is the web access the sources need.
type siteFetcher interface {
	Body(ctx context.Context, rawURL string, limit int64) ([]byte, error)
	Fetch(ctx context.Context, rawURL string) (*Page, error)
}

// SitemapSource reads a site's sitemap and the schema.org Event of each event
// page. It covers agendaelectronica.uy, Entraste, MiEntrada, Venti, Sold Out
// and Eleven Flow.
type SitemapSource struct {
	Site       string
	Sitemap    string
	Keep       func(u *url.URL) bool // which sitemap URLs are event pages
	Electronic bool
	MaxPages   int           // pages read per run (Venti asks for 10 s between requests)
	MaxAge     time.Duration // skip pages whose <lastmod> is older than this (0: no limit)
	// Countries are the countries whose events are kept ("UY", "AR"). A page
	// that doesn't say where the event is counts as the only country listed;
	// with several, it is left out.
	Countries []string
	// RequireCountry leaves out pages that don't say their country.
	RequireCountry bool
	// Filter, when set, keeps only the sitemap URLs worth reading (a general
	// agenda: those whose name sounds electronic; dated URLs: the upcoming ones).
	Filter func(loc string, w Window) bool
	// Prepare, when set, fixes a page the site's own way before it is read
	// (Sold Out: its JSON-LD image is a card it draws, the flyer is elsewhere).
	Prepare func(page *Page)
	Web     siteFetcher
	Now     func() time.Time
}

func (s *SitemapSource) Name() string { return s.Site }

type sitemapEntry struct {
	loc     string
	lastmod time.Time
}

var (
	sitemapURL     = regexp.MustCompile(`(?s)<url>(.*?)</url>`)
	sitemapLoc     = regexp.MustCompile(`<loc>\s*([^<\s]+)\s*</loc>`)
	sitemapLastmod = regexp.MustCompile(`<lastmod>\s*([^<\s]+)\s*</lastmod>`)
)

func parseSitemap(body []byte) []sitemapEntry {
	var out []sitemapEntry
	for _, m := range sitemapURL.FindAllSubmatch(body, -1) {
		loc := sitemapLoc.FindSubmatch(m[1])
		if loc == nil {
			continue
		}
		e := sitemapEntry{loc: strings.TrimSpace(string(loc[1]))}
		if lm := sitemapLastmod.FindSubmatch(m[1]); lm != nil {
			for _, layout := range []string{time.RFC3339, "2006-01-02"} {
				if t, err := time.Parse(layout, string(lm[1])); err == nil {
					e.lastmod = t
					break
				}
			}
		}
		out = append(out, e)
	}
	return out
}

func (s *SitemapSource) List(ctx context.Context, w Window, known func(string) bool) ([]Listing, error) {
	body, err := s.Web.Body(ctx, s.Sitemap, 4<<20)
	if err != nil {
		return nil, fmt.Errorf("%s: sitemap: %w", s.Site, err)
	}
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	var entries []sitemapEntry
	for _, e := range parseSitemap(body) {
		u, err := url.Parse(e.loc)
		if err != nil || (s.Keep != nil && !s.Keep(u)) || known(cleanURL(e.loc)) || (s.Filter != nil && !s.Filter(e.loc, w)) {
			continue
		}
		if s.MaxAge > 0 && !e.lastmod.IsZero() && now.Sub(e.lastmod) > s.MaxAge {
			continue
		}
		entries = append(entries, e)
	}
	// Recently changed pages first: new events are there.
	sort.SliceStable(entries, func(a, b int) bool { return entries[a].lastmod.After(entries[b].lastmod) })
	if s.MaxPages > 0 && len(entries) > s.MaxPages {
		entries = entries[:s.MaxPages]
	}
	var out []Listing
	failed := 0
	for _, e := range entries {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		page, err := s.Web.Fetch(ctx, e.loc)
		if err != nil {
			failed++
			log.Printf("%s: %s: %v", s.Site, e.loc, err)
			continue
		}
		if s.Prepare != nil {
			s.Prepare(page)
		}
		if s.RequireCountry && (page.Event() == nil || page.Event().CountryCode() == "") {
			continue
		}
		if l, ok := listingFromPage(s.Site, page, w, s.Countries...); ok {
			l.Electronic = s.Electronic
			out = append(out, l)
		}
	}
	log.Printf("%s: %d páginas leídas, %d eventos en la ventana", s.Site, len(entries)-failed, len(out))
	if len(entries) > 0 && failed == len(entries) {
		return nil, fmt.Errorf("%s: no se pudo leer ninguna página de evento", s.Site)
	}
	return out, nil
}

// listingFromPage turns a page's schema.org event into a listing, if it is a
// confirmed event inside the window in one of countries (Uruguay when none is
// given). A page that doesn't say its country is only accepted when a single
// country is allowed.
func listingFromPage(site string, page *Page, w Window, countries ...string) (Listing, bool) {
	if len(countries) == 0 {
		countries = []string{CountryUY.Code}
	}
	ld := page.Event()
	if ld == nil || ld.Cancelled() {
		return Listing{}, false
	}
	code := ld.CountryCode()
	if code == "" && len(countries) == 1 {
		code = countries[0]
	}
	if !contains(countries, code) {
		return Listing{}, false
	}
	country, _ := CountryByCode(code)
	city := ld.Locality
	if city == "" && code == "AR" {
		city = cityFromAddress(ld.Street)
	}
	address := ld.Street
	if normalize(address) == normalize(ld.Venue) || normalize(address) == normalize(city) {
		address = ""
	}
	ev, err := Validate(Candidate{
		Title:       ld.Name,
		Country:     code,
		StartsAt:    ld.StartDate,
		EndsAt:      ld.EndDate,
		VenueName:   ld.Venue,
		Address:     address,
		City:        city,
		Region:      ld.Region,
		Lineup:      ld.Performers,
		Description: stripTags(ld.Description),
		EventURL:    page.FinalURL,
	}, w)
	if err != nil {
		return Listing{}, false
	}
	if u, err := url.Parse(page.FinalURL); err == nil && isTicketHost(u.Hostname()) {
		ev.TicketURL = cleanURL(page.FinalURL)
	}
	preferFullFlyer(page)
	l := Listing{Event: ev, Page: page, Site: site}
	if ld.Lat != nil && ld.Lng != nil && country.Contains(*ld.Lat, *ld.Lng) {
		l.Place = &Place{Lat: *ld.Lat, Lng: *ld.Lng, City: city,
			Department: zoneFor(code, ld.Region, city, ld.Street, *ld.Lat, *ld.Lng, true)}
	}
	return l, true
}

// preferFullFlyer moves the uncropped rendition of a flyer first:
// agendaelectronica.uy declares a cropped cover ("resize=cover") and the whole
// flyer ("resize=contain").
func preferFullFlyer(page *Page) {
	for n, img := range page.Images {
		if strings.Contains(img, "resize=contain") {
			page.Images = append([]string{img}, append(append([]string{}, page.Images[:n]...), page.Images[n+1:]...)...)
			return
		}
	}
}

var tag = regexp.MustCompile(`<[^>]*>`)

func stripTags(s string) string { return clean(tag.ReplaceAllString(s, " "), 1200) }

// DefaultSources are the sites read directly on every run, for the given
// countries (both when none). Sites that block bots or forbid them in robots.txt
// are not read: their events only come from the web search, and only their
// pages that robots.txt allows are read then. Checked on 2026-12-14:
//   - Uruguay: agendaelectronica.uy (electronic only), Entraste, MiEntrada,
//     Cobra Ticket, Venti. Passline answers bots with a challenge; Redtickets
//     forbids bots.
//   - Argentina: Bombo and Sold Out (electronic only; Sold Out also lists Punta
//     del Este), Eleven Flow (its "electronic" agendas by city, which mix other
//     parties: they go through the genre filter), Venti. Passline,
//     Eventbrite (robots.txt), Resident Advisor and Shotgun (403/429), and
//     Alpogo and Underpass (their robots.txt forbid using content for AI) are
//     not read. AllAccess, Ticketek, LivePass and Tu Entrada sell mostly
//     concerts and theatre, and have no list worth reading: search only.
func DefaultSources(web *Web, countries ...string) []Source {
	if len(countries) == 0 {
		countries = []string{CountryUY.Code, CountryAR.Code}
	}
	pathPrefix := func(prefix string) func(*url.URL) bool {
		return func(u *url.URL) bool { return strings.HasPrefix(u.Path, prefix) && len(u.Path) > len(prefix) }
	}
	uy, ar := contains(countries, CountryUY.Code), contains(countries, CountryAR.Code)
	var out []Source
	if uy {
		out = append(out,
			&SitemapSource{Site: "agendaelectronica.uy", Sitemap: "https://agendaelectronica.uy/sitemap.xml", Keep: agendaEventPage,
				Electronic: true, MaxPages: 150, MaxAge: 120 * 24 * time.Hour, Countries: []string{"UY"}, Web: web},
			&SitemapSource{Site: "Entraste", Sitemap: "https://app.entraste.com/sitemap.xml", Keep: pathPrefix("/events/"), MaxPages: 120,
				Countries: []string{"UY"}, Web: web},
			&SitemapSource{Site: "MiEntrada", Sitemap: "https://mientrada.com.uy/sitemap/events.xml", Keep: pathPrefix("/evento/"), MaxPages: 120,
				Countries: []string{"UY"}, Web: web},
			&CobraSource{Web: web, Base: "https://cobraticket.uy"},
		)
	}
	// Venti sells in both countries and asks for 10 s between requests: only the
	// most recently changed pages, and only those that say where the event is.
	out = append(out, &SitemapSource{Site: "Venti", Sitemap: "https://venti.live/sitemap.xml", Keep: pathPrefix("/evento/"),
		MaxPages: 80, MaxAge: 90 * 24 * time.Hour, Countries: countries, RequireCountry: true, Web: web})
	// Sold Out lists Buenos Aires and Punta del Este: both countries' events come from it.
	out = append(out, &SitemapSource{Site: "Sold Out", Sitemap: "https://soldout.ar/sitemap/eventos.xml", Keep: pathPrefix("/eventos/"),
		Filter: datedURLInWindow, Electronic: true, MaxPages: 150, Countries: countries, RequireCountry: true, Web: web})
	if ar {
		out = append(out,
			&BomboSource{Web: web, Base: "https://wearebombo.com"},
			&ListPageSource{Site: "Eleven Flow", Base: "https://elevenflow.app", Lists: elevenFlowLists,
				Link: elevenFlowLink, Filter: datedURLInWindow, MaxPages: 150, Countries: []string{"AR"}, Web: web},
		)
	}
	return out
}
