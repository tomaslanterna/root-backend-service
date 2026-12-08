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
	Place      *Place // when the page gives coordinates inside Uruguay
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
// page. It covers Entraste, Venti, MiEntrada and agendaelectronica.uy.
type SitemapSource struct {
	Site       string
	Sitemap    string
	Keep       func(u *url.URL) bool // which sitemap URLs are event pages
	Electronic bool
	MaxPages   int           // pages read per run (Venti asks for 10 s between requests)
	MaxAge     time.Duration // skip pages whose <lastmod> is older than this (0: no limit)
	// RequireUruguay keeps only pages that place the event in Uruguay (Venti
	// mostly sells in Argentina, and some of its pages don't name the country).
	RequireUruguay bool
	Web            siteFetcher
	Now            func() time.Time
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
		if err != nil || (s.Keep != nil && !s.Keep(u)) || known(cleanURL(e.loc)) {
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
		if ld := page.Event(); s.RequireUruguay && (ld == nil || !ld.SaysUruguay()) {
			continue
		}
		if l, ok := listingFromPage(s.Site, page, w); ok {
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
// confirmed event in Uruguay inside the window.
func listingFromPage(site string, page *Page, w Window) (Listing, bool) {
	ld := page.Event()
	if ld == nil || ld.Cancelled() || !ld.InUruguay() {
		return Listing{}, false
	}
	city := firstNonEmpty(ld.Locality, ld.Region)
	address := ld.Street
	if normalize(address) == normalize(ld.Venue) || normalize(address) == normalize(city) {
		address = ""
	}
	ev, err := Validate(Candidate{
		Title:       ld.Name,
		StartsAt:    ld.StartDate,
		EndsAt:      ld.EndDate,
		VenueName:   ld.Venue,
		Address:     address,
		City:        city,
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
	if ld.Lat != nil && ld.Lng != nil && InUruguay(*ld.Lat, *ld.Lng) {
		l.Place = &Place{Lat: *ld.Lat, Lng: *ld.Lng, City: city, Department: departmentOf(ld.Region)}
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

// DefaultSources are the sites read directly on every run. Passline is behind a
// bot challenge and Redtickets forbids bots in its robots.txt, so their events
// only come from the web search.
func DefaultSources(web *Web) []Source {
	pathPrefix := func(prefix string) func(*url.URL) bool {
		return func(u *url.URL) bool { return strings.HasPrefix(u.Path, prefix) && len(u.Path) > len(prefix) }
	}
	return []Source{
		&SitemapSource{Site: "agendaelectronica.uy", Sitemap: "https://agendaelectronica.uy/sitemap.xml", Keep: agendaEventPage,
			Electronic: true, MaxPages: 150, MaxAge: 120 * 24 * time.Hour, Web: web},
		&SitemapSource{Site: "Entraste", Sitemap: "https://app.entraste.com/sitemap.xml", Keep: pathPrefix("/events/"), MaxPages: 120, Web: web},
		&SitemapSource{Site: "MiEntrada", Sitemap: "https://mientrada.com.uy/sitemap/events.xml", Keep: pathPrefix("/evento/"), MaxPages: 120, Web: web},
		// Venti lists Argentina too and asks for 10 s between requests: only the most recently changed pages.
		&SitemapSource{Site: "Venti", Sitemap: "https://venti.live/sitemap.xml", Keep: pathPrefix("/evento/"), MaxPages: 40, MaxAge: 90 * 24 * time.Hour,
			RequireUruguay: true, Web: web},
		&CobraSource{Web: web, Base: "https://cobraticket.uy"},
	}
}
