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

// agendaelectronica.uy lists electronic-music events in Uruguay. The weekly
// import reads it as a SitemapSource (see DefaultSources); the flyer backfill
// uses AgendaSource. Both read its public sitemap and the structured data
// (JSON-LD) of event pages with plain code, so no language model ever reads that
// site's content, and both stay inside its robots.txt (in particular they never
// touch /ir).

// agendaFetcher is the web access AgendaSource needs.
type agendaFetcher interface {
	Body(ctx context.Context, rawURL string, limit int64) ([]byte, error)
	DownloadImage(ctx context.Context, rawURL string) ([]byte, string, error)
}

// AgendaSource finds flyers of stored events on agendaelectronica.uy. An event
// is only accepted when the page's date matches the stored event's date.
type AgendaSource struct {
	Web  agendaFetcher
	Base string // https://agendaelectronica.uy

	loaded bool
	paths  []string
}

func NewAgendaSource(web *Web) *AgendaSource {
	return &AgendaSource{Web: web, Base: "https://agendaelectronica.uy"}
}

var topLevel = regexp.MustCompile(`^/[a-z0-9-]+$`)

// notEventPages are top-level paths that are sections, not events.
var notEventPages = map[string]bool{
	"/explorar": true, "/salir": true, "/publicar": true, "/replay": true, "/descubrir": true, "/artistas": true,
	"/organizadores": true, "/cuenta": true, "/privacidad": true, "/terminos": true, "/quienes-somos": true,
}

// agendaEventPage tells an event page (/tremont-vol-3) from a section.
func agendaEventPage(u *url.URL) bool {
	return topLevel.MatchString(u.Path) && !notEventPages[u.Path]
}

func (a *AgendaSource) sitemap(ctx context.Context) ([]string, error) {
	if a.loaded {
		return a.paths, nil
	}
	body, err := a.Web.Body(ctx, a.Base+"/sitemap.xml", 2<<20)
	if err != nil {
		return nil, err
	}
	for _, e := range parseSitemap(body) {
		if u, err := url.Parse(e.loc); err == nil && agendaEventPage(u) {
			a.paths = append(a.paths, u.Path)
		}
	}
	a.loaded = true
	return a.paths, nil
}

// sameDay reports whether the page's start date is the stored event's day (a
// day either side is accepted: parties that run past midnight are filed either way).
func sameDay(startDate string, stored time.Time) bool {
	var day time.Time
	if t, err := time.Parse(time.RFC3339, startDate); err == nil {
		t = t.In(Montevideo)
		day = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	} else if t, err := time.Parse("2006-01-02", startDate); err == nil {
		day = t
	} else if t, err := parseLocal(startDate); err == nil { // "2027-01-07 23:59:00" (Cobra Ticket)
		day = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	} else {
		return false
	}
	stored = time.Date(stored.Year(), stored.Month(), stored.Day(), 0, 0, 0, 0, time.UTC)
	gap := day.Sub(stored)
	return gap >= -24*time.Hour && gap <= 24*time.Hour
}

// pickImage prefers the full-flyer rendition ("contain") over the cropped cover.
func pickImage(images []string) string {
	for _, img := range images {
		if strings.Contains(img, "resize=contain") {
			return img
		}
	}
	if len(images) > 0 {
		return images[0]
	}
	return ""
}

// FindFlyer returns the flyer of the event stored as ev, if the site lists it.
func (a *AgendaSource) FindFlyer(ctx context.Context, ev Event) (*FlyerResult, error) {
	paths, err := a.sitemap(ctx)
	if err != nil {
		return nil, fmt.Errorf("agendaelectronica: %w", err)
	}
	tried := 0
	for _, path := range paths {
		if !namesEvent(ev.Title, a.Base+path) {
			continue
		}
		if tried++; tried > 6 {
			break
		}
		pageURL := a.Base + path
		body, err := a.Web.Body(ctx, pageURL, maxPageBytes)
		if err != nil {
			log.Printf("%q: %s: %v", ev.Title, pageURL, err)
			continue
		}
		base, _ := url.Parse(pageURL)
		found := parsePage(base, body).Event()
		if found == nil || !sameDay(found.StartDate, ev.StartsAt) || !sharesDistinctive(ev.Title, found.Name) {
			continue
		}
		img := pickImage(found.Images)
		if img == "" || genericImage(img) {
			continue
		}
		data, mime, err := a.Web.DownloadImage(ctx, img)
		if err != nil {
			log.Printf("%q: imagen de %s descartada: %v", ev.Title, pageURL, err)
			continue
		}
		return &FlyerResult{Data: data, MIME: mime, ImageURL: img, PageURL: pageURL}, nil
	}
	return nil, fmt.Errorf("agendaelectronica: sin evento que coincida")
}
