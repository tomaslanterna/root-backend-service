package eventimport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
)

// Pages is the web access the importer needs.
type Pages interface {
	Fetch(ctx context.Context, rawURL string) (*Page, error)
	DownloadImage(ctx context.Context, rawURL string) ([]byte, string, error)
}

// PageFinder looks up the pages of one specific event.
type PageFinder interface {
	FindPages(ctx context.Context, ev Event) ([]string, error)
}

// Uploader stores a flyer, and removes it again when the event can't be saved.
type Uploader interface {
	Upload(ctx context.Context, key, contentType string, data []byte) error
	Delete(ctx context.Context, key string) error
}

// Tickets reads prices and tiers from the content of a ticket page that the
// importer already read (within robots.txt).
type Tickets interface {
	Fetch(ctx context.Context, title, date, location, ticketURL, content string) (source string, tiers []Tier, err error)
}

type Options struct {
	DryRun        bool
	AllowNoFlyer  bool
	AllowNoCoords bool
	Max           int // most events created per run
}

// Result is the outcome for one candidate.
type Result struct {
	Title   string
	Date    time.Time
	Venue   string
	Created bool
	ID      string
	Reason  string // why it was skipped
	Detail  string // what was found, for the report
}

type Importer struct {
	Discoverer Discoverer // optional: web search with Gemini
	Sources    []Source   // sites read directly (ticket sellers, agendaelectronica.uy)
	Classifier Classifier // keeps the electronic-music events of the ticket sellers
	Finder     PageFinder // optional: searches for the pages of events the first pass found none for
	Geocoder   Geocoder
	Pages      Pages
	Uploader   Uploader
	Tickets    Tickets
	Store      Store
	Excluded   []Exclusion // events deleted on purpose: never created again
	Options    Options
	Now        func() time.Time

	problems []string
}

// Problems lists what failed during the last run without stopping it (a
// search, a site, an upload, an insert). The command exits with an error when
// there is any, so a broken source doesn't go unnoticed.
func (i *Importer) Problems() []string { return i.problems }

func (i *Importer) problem(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	log.Print(msg)
	i.problems = append(i.problems, msg)
}

// Run discovers events in the window and stores the ones that pass every check.
func (i *Importer) Run(ctx context.Context, w Window) ([]Result, error) {
	i.problems = nil
	existing, err := i.Store.Upcoming(ctx, w.From, w.To)
	if err != nil {
		return nil, err
	}
	venues, err := i.Store.Venues(ctx)
	if err != nil {
		return nil, err
	}
	stored := map[string]bool{}
	for _, e := range existing {
		for _, u := range []string{e.SourceURL, e.TicketURL} {
			if u = cleanURL(u); u != "" {
				stored[u] = true
			}
		}
	}
	for _, x := range i.Excluded {
		for _, u := range x.URLs {
			stored[u] = true // not even read
		}
	}
	known := func(u string) bool { return stored[cleanURL(u)] }

	var results []Result
	var queue []*item

	// 1. Sites read directly: their pages are the evidence.
	var listings []Listing
	for _, src := range i.Sources {
		found, err := src.List(ctx, w, known)
		if err != nil {
			i.problem("%s: %v", src.Name(), err)
		}
		listings = append(listings, found...)
	}
	for _, l := range i.electronic(ctx, listings) {
		queue = mergeListing(queue, l)
	}

	// 2. Web search, for whatever those sites don't list.
	if i.Discoverer != nil {
		candidates, err := i.Discoverer.Discover(ctx, w)
		var partial *PartialError
		if errors.As(err, &partial) {
			i.problems = append(i.problems, partial.Problems...)
		} else if err != nil {
			if len(i.Sources) == 0 {
				return nil, err
			}
			i.problem("búsqueda web: %v", err)
		}
		for _, c := range candidates {
			ev, err := Validate(c, w)
			if err != nil {
				results = append(results, Result{Title: clean(c.Title, 140), Venue: clean(c.VenueName, 120), Reason: err.Error()})
				continue
			}
			queue = mergeInto(queue, ev, c.Sources)
		}
	}
	sort.SliceStable(queue, func(a, b int) bool { return queue[a].ev.StartsAt.Before(queue[b].ev.StartsAt) })

	created := 0
	for _, it := range queue {
		res := Result{Title: it.ev.Title, Date: it.ev.StartsAt, Venue: it.ev.VenueName}
		if i.Options.Max > 0 && created >= i.Options.Max {
			res.Reason = "límite de eventos por corrida"
			results = append(results, res)
			continue
		}
		var read []string
		for _, p := range it.read {
			read = append(read, p.FinalURL)
		}
		if x := exclusionFor(i.Excluded, it.ev, read...); x != nil {
			res.Reason = x.reason()
			results = append(results, res)
			continue
		}
		if dup, with := Duplicate(it.ev, "", existing); dup {
			res.Reason = "ya existe: " + with
			results = append(results, res)
			continue
		}
		id, source, detail, err := i.process(ctx, it, venues, existing)
		if err != nil {
			res.Reason = err.Error()
			log.Printf("omitido %q: %v", it.ev.Title, err)
		} else {
			res.Created, res.ID, res.Detail = true, id, detail
			existing = append(existing, Existing{ID: id, Title: it.ev.Title, Location: it.ev.VenueName, Date: it.ev.StartsAt, SourceURL: source})
			created++
		}
		results = append(results, res)
	}
	return results, nil
}

// electronic keeps the listings that are electronic-music events. Sites that
// only list electronic music skip the check; if the check fails, the other
// listings are left out rather than imported unchecked.
func (i *Importer) electronic(ctx context.Context, listings []Listing) []Listing {
	var keep, ask []Listing
	for _, l := range listings {
		if l.Electronic {
			keep = append(keep, l)
		} else {
			ask = append(ask, l)
		}
	}
	if len(ask) == 0 {
		return keep
	}
	if i.Classifier == nil {
		log.Printf("sin clasificador: %d eventos de ticketeras sin revisar quedan afuera", len(ask))
		return keep
	}
	ok, err := i.Classifier.Electronic(ctx, ask)
	if err != nil {
		i.problem("clasificando %d eventos de ticketeras: %v", len(ask), err)
		return keep
	}
	for n, l := range ask {
		if ok[n] {
			keep = append(keep, l)
		}
	}
	log.Printf("ticketeras: %d de %d eventos son de música electrónica", len(keep)-(len(listings)-len(ask)), len(ask))
	return keep
}

// process verifies, enriches and stores one event.
func (i *Importer) process(ctx context.Context, it *item, venues map[string]KnownVenue, existing []Existing) (id, source, detail string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	ev := it.ev
	out := NewEvent{Event: ev}

	// 1. A real page about this event: the pages a site listed it on, then
	// the URLs the web search suggested.
	pages := append([]*Page{}, it.read...)
	var ticketPage *Page
	for _, p := range pages {
		if ticketPage == nil && isTicketURL(p.FinalURL) {
			ticketPage = p
		}
	}
	if ticketPage == nil && (len(it.tickets)+len(it.pages)+len(it.sources) > 0 || len(pages) == 0) {
		more, tp := i.verify(ctx, ev, it.tickets, it.pages, it.sources)
		pages = append(pages, more...)
		if ticketPage == nil {
			ticketPage = tp
		}
	}
	if len(pages) == 0 && i.Finder != nil {
		found, err := i.Finder.FindPages(ctx, ev)
		if err != nil {
			log.Printf("%q: búsqueda puntual falló: %v", ev.Title, err)
		}
		pages, ticketPage = i.verify(ctx, ev, nil, nil, found)
	}
	if len(pages) == 0 {
		return "", "", "", fmt.Errorf("sin página verificable del evento")
	}
	for _, p := range pages {
		if x := exclusionFor(i.Excluded, ev, p.FinalURL); x != nil {
			return "", "", "", errors.New(x.reason())
		}
	}
	out.SourceURL = cleanURL(pages[0].FinalURL)
	if dup, with := Duplicate(ev, out.SourceURL, existing); dup {
		return "", "", "", fmt.Errorf("ya existe: %s", with)
	}
	if ticketPage != nil {
		out.TicketURL = cleanURL(ticketPage.FinalURL)
		if dup, with := Duplicate(ev, out.TicketURL, existing); dup {
			return "", "", "", fmt.Errorf("ya existe: %s", with)
		}
	}

	// 2. Coordinates: the site's own, venues we already know, then OpenStreetMap.
	if it.place != nil {
		out.Place, out.HasPlace = *it.place, true
	} else if known, ok := venues[normalize(ev.VenueName)]; ok {
		out.Place, out.HasPlace = Place{Lat: known.Lat, Lng: known.Lng, City: known.City, Department: known.Department}, true
	} else if place, err := i.Geocoder.Geocode(ctx, ev.VenueName, ev.Address, ev.City); err != nil {
		log.Printf("geocodificando %q: %v", ev.VenueName, err)
	} else if place != nil {
		out.Place, out.HasPlace = *place, true
	}
	if out.HasPlace && out.Place.Department == "" {
		if known, ok := venues[normalize(ev.VenueName)]; ok {
			out.Place.Department = known.Department
		}
	}
	if !out.HasPlace && !i.Options.AllowNoCoords {
		return "", "", "", fmt.Errorf("no se pudo ubicar el venue %q", ev.VenueName)
	}

	// 3. Flyer: the image the page declares for the event first (JSON-LD), then its share images.
	var flyer []byte
	var mime, flyerURL string
	for _, page := range pages {
		for _, img := range page.Images {
			if genericImage(img) {
				continue
			}
			data, m, err := i.Pages.DownloadImage(ctx, img)
			if err != nil {
				log.Printf("%q: imagen %s descartada: %v", ev.Title, img, err)
				continue
			}
			flyer, mime, flyerURL = data, m, img
			break
		}
		if flyer != nil {
			break
		}
	}
	if flyer == nil && !i.Options.AllowNoFlyer {
		return "", "", "", fmt.Errorf("sin flyer utilizable")
	}

	// 4. Tickets, from the page we already read (within robots.txt).
	if ticketPage != nil {
		src, tiers, err := i.Tickets.Fetch(ctx, ev.Title, ev.StartsAt.Format("2006-01-02 15:04"), ev.VenueName, out.TicketURL, ticketContent(ticketPage))
		if err != nil {
			log.Printf("entradas de %q: %v", ev.Title, err)
		} else if len(tiers) > 0 {
			out.Tiers, out.TiersFetched = tiers, true
			out.TicketSource = ticketSource(src, out.TicketURL)
		}
		if len(out.Tiers) == 0 {
			if ld := ticketPage.Event(); ld != nil && ld.Price != nil {
				// The seller's own "desde" price, when the tiers can't be read.
				out.Tiers = []Tier{{Name: "General - Desde", Price: ld.Price, Currency: strings.ToUpper(ld.Currency)}}
				out.TiersFetched = true
			}
		}
	}
	if out.TicketSource == "" {
		out.TicketSource = out.TicketURL
	}

	if i.Options.DryRun {
		return "(dry-run)", out.SourceURL, summary(out, flyerURL), nil
	}
	if flyer != nil {
		out.BannerKey = fmt.Sprintf("events/%d_%s.%s", i.now().UnixNano(), slug(ev.Title), Extension(mime))
		if err := i.Uploader.Upload(ctx, out.BannerKey, mime, flyer); err != nil {
			i.problem("%q: subiendo flyer: %v", ev.Title, err)
			return "", "", "", fmt.Errorf("subiendo flyer: %w", err)
		}
	}
	id, err = i.Store.Insert(ctx, out)
	if err != nil {
		i.problem("%q: %v", ev.Title, err)
		if out.BannerKey != "" {
			// Don't leave the flyer of an event that doesn't exist in the bucket.
			if derr := i.Uploader.Delete(context.WithoutCancel(ctx), out.BannerKey); derr != nil {
				i.problem("%q: no se pudo borrar el flyer huérfano %s: %v", ev.Title, out.BannerKey, derr)
			}
		}
		return "", "", "", err
	}
	return id, out.SourceURL, summary(out, flyerURL), nil
}

// ticketContent is what the ticket reader gets: the seller's structured data
// and the page's visible text (not its raw HTML).
func ticketContent(p *Page) string {
	var b strings.Builder
	if ld := p.Event(); ld != nil {
		if raw, err := json.Marshal(ld); err == nil {
			b.WriteString("Datos estructurados del evento: ")
			b.Write(raw)
			b.WriteString("\n\n")
		}
	}
	b.WriteString("Texto de la página: ")
	b.WriteString(p.Visible)
	return b.String()
}

// ticketSource keeps what the ticket reader reports as the source only when it
// is a clean URL on the same ticket seller as the page it read; otherwise the
// ticket page itself is the source.
func ticketSource(reported, ticketURL string) string {
	src := cleanURL(reported)
	if src == "" {
		return ticketURL
	}
	a, errA := url.Parse(src)
	b, errB := url.Parse(ticketURL)
	if errA != nil || errB != nil || !isTicketHost(a.Hostname()) ||
		strings.TrimPrefix(a.Hostname(), "www.") != strings.TrimPrefix(b.Hostname(), "www.") {
		return ticketURL
	}
	return src
}

func (i *Importer) now() time.Time {
	if i.Now != nil {
		return i.Now()
	}
	return time.Now()
}

func uniqueURLs(urls ...string) []string {
	seen := map[string]bool{}
	var out []string
	for _, u := range urls {
		if u != "" && !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	return out
}

// item is one distinct event with every URL found for it across searches.
type item struct {
	ev      Event
	tickets []string
	pages   []string
	sources []string // pages the searches consulted; matched to the event by code
	read    []*Page  // pages a site listed it on, already read and parsed
	place   *Place   // coordinates given by one of those pages
}

// mergeListing adds an event read from a site. The same party sold on two
// sites (or listed on agendaelectronica.uy and sold on Entraste) is one item
// with both pages; the first site's data wins.
func mergeListing(queue []*item, l Listing) []*item {
	for _, it := range queue {
		if same, _ := Duplicate(l.Event, "", []Existing{{Title: it.ev.Title, Location: it.ev.VenueName, Date: it.ev.StartsAt}}); !same {
			continue
		}
		it.read = append(it.read, l.Page)
		if it.place == nil {
			it.place = l.Place
		}
		fillEvent(&it.ev, l.Event)
		return queue
	}
	return append(queue, &item{ev: l.Event, read: []*Page{l.Page}, place: l.Place})
}

// fillEvent completes ev with what other has and ev lacks.
func fillEvent(ev *Event, other Event) {
	if len(other.Lineup) > len(ev.Lineup) {
		ev.Lineup = other.Lineup
	}
	if ev.Genre == "" {
		ev.Genre = other.Genre
	}
	if ev.Address == "" {
		ev.Address = other.Address
	}
	if ev.City == "" {
		ev.City = other.City
	}
	if ev.Description == "" {
		ev.Description = other.Description
	}
	if ev.EndsAt == nil {
		ev.EndsAt = other.EndsAt
	}
}

// mergeInto adds ev to the queue, folding it into an event it duplicates so
// the same party found by several searches is processed once.
func mergeInto(queue []*item, ev Event, sources []string) []*item {
	for _, it := range queue {
		same, _ := Duplicate(ev, "", []Existing{{Title: it.ev.Title, Location: it.ev.VenueName, Date: it.ev.StartsAt}})
		if !same {
			continue
		}
		it.tickets = append(it.tickets, nonEmpty(ev.TicketURL)...)
		it.pages = append(it.pages, nonEmpty(ev.EventURL)...)
		it.sources = append(it.sources, sources...)
		fillEvent(&it.ev, ev)
		return queue
	}
	return append(queue, &item{ev: ev, tickets: nonEmpty(ev.TicketURL), pages: nonEmpty(ev.EventURL), sources: sources})
}

func nonEmpty(s string) []string {
	if s == "" {
		return nil
	}
	return []string{s}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// ticketHosts are ticket sellers whose event pages carry the price and flyer.
var ticketHosts = []string{
	"passline.com", "tickantel.com.uy", "redtickets.uy", "entraste.com", "eventbrite.com", "eventbrite.com.uy",
	"eventbrite.com.ar", "vamoseventos.com", "ticketek.com.uy", "venti.com.uy", "venti.live", "mientrada.com.uy",
	"mi-entrada.com.uy", "get-in.com", "ticketfacil.com.uy", "wearebombo.com", "cobraticket.uy", "cobraticket.com",
	"logintkt.com",
}

// validDate is true for a date the importer can read (an unreadable one is no evidence).
func validDate(s string) bool {
	if _, err := parseLocal(s); err == nil {
		return true
	}
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

var isoDateInURL = regexp.MustCompile(`(20[0-9]{2})-([01][0-9])-([0-3][0-9])`)

// dateConflict explains why a page is about another date than ev: the event
// the page declares (JSON-LD) or a full date in its URL falls on another day.
// A page with no date at all is not a conflict.
func dateConflict(page *Page, ev Event) string {
	if ld := page.Event(); ld != nil && validDate(ld.StartDate) && !sameDay(ld.StartDate, ev.StartsAt) {
		return "la página dice " + ld.StartDate
	}
	if u, err := url.Parse(page.FinalURL); err == nil {
		if m := isoDateInURL.FindString(u.Path); m != "" && !sameDay(m, ev.StartsAt) {
			return "la URL dice " + m
		}
	}
	return ""
}

func isTicketURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && isTicketHost(u.Hostname())
}

func isTicketHost(host string) bool {
	host = strings.TrimPrefix(strings.ToLower(host), "www.")
	for _, h := range ticketHosts {
		if host == h || strings.HasSuffix(host, "."+h) {
			return true
		}
	}
	return false
}

// matchingSources keeps the consulted pages whose URL path names the event:
// that tells an event's own page apart from a listing or a news article.
func matchingSources(title string, sources []string) []string {
	var out []string
	for _, raw := range sources {
		if namesEvent(title, raw) {
			out = append(out, raw)
		}
	}
	return out
}

func filterURLs(urls []string, keep func(host string) bool) []string {
	var out []string
	for _, raw := range urls {
		if u, err := url.Parse(raw); err == nil && keep(u.Hostname()) {
			out = append(out, raw)
		}
	}
	return out
}

func firstN(s []string, n int) []string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// verify reads the candidate pages and keeps those that really are about the
// event. Consulted sources only count if their URL names the event.
func (i *Importer) verify(ctx context.Context, ev Event, ticketURLs, pageURLs, sources []string) (pages []*Page, ticketPage *Page) {
	matched := matchingSources(ev.Title, sources)
	tickets := append(append([]string{}, ticketURLs...), filterURLs(matched, isTicketHost)...)
	others := append(append([]string{}, pageURLs...), filterURLs(matched, func(h string) bool { return !isTicketHost(h) })...)
	urls := firstN(uniqueURLs(append(append([]string{}, tickets...), others...)...), 6)
	if len(urls) == 0 {
		log.Printf("%q: no hay ninguna URL candidata", ev.Title)
	}
	for _, raw := range urls {
		if !namesEvent(ev.Title, raw) {
			log.Printf("%q: %s no es la página propia del evento (la URL no lo nombra)", ev.Title, raw)
			continue
		}
		page, err := i.Pages.Fetch(ctx, raw)
		if err != nil {
			log.Printf("%q: no se pudo leer %s: %v", ev.Title, raw, err)
			continue
		}
		if page.Article {
			log.Printf("%q: %s es una nota, no la página del evento", ev.Title, raw)
			continue
		}
		if !page.Matches(ev.Title) {
			log.Printf("%q: %s no habla de este evento (título de la página: %q)", ev.Title, raw, page.Title)
			continue
		}
		if why := dateConflict(page, ev); why != "" {
			log.Printf("%q: %s es de otra fecha (%s)", ev.Title, raw, why)
			continue
		}
		pages = append(pages, page)
		if ticketPage == nil && contains(tickets, raw) {
			ticketPage = page
		}
	}
	return pages, ticketPage
}

func summary(ev NewEvent, flyerURL string) string {
	where := "sin coordenadas"
	if ev.HasPlace {
		where = fmt.Sprintf("%.5f,%.5f %s/%s", ev.Place.Lat, ev.Place.Lng, ev.Place.City, ev.Place.Department)
	}
	return fmt.Sprintf("fuente: %s\n      flyer: %s\n      lugar: %s · entradas: %d tandas · lineup: %d", ev.SourceURL, firstNonEmpty(flyerURL, "—"), where, len(ev.Tiers), len(ev.Lineup))
}

// namesEvent reports whether a URL's path names the event, which tells the
// event's own page apart from a listing, a home page or a news article. A
// title with no identifying word only needs half its words in the path.
func namesEvent(title, raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	path := tokens(u.Path)
	if want := distinctive(title); len(want) > 0 {
		for w := range want {
			if path[w] {
				return true
			}
		}
		return false
	}
	want := tokens(title)
	shared := 0
	for w := range want {
		if path[w] {
			shared++
		}
	}
	return len(want) > 0 && float64(shared)/float64(len(want)) >= 0.5
}

// genericImage spots a site's logo or default share image, which is never an
// event's flyer. Only the file path counts (a CDN host or a signed query may
// contain anything), and only whole words of it: "default-share.png" is
// generic, ".../defaultsize/fiesta.jpg" is not.
func genericImage(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return true
	}
	path := strings.ToLower(u.Path)
	for _, marker := range []string{"og-image", "og_image", "/brand/", "banner-default", "opengraph-default"} {
		if strings.Contains(path, marker) {
			return true
		}
	}
	for _, word := range strings.FieldsFunc(path, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		switch word {
		case "logo", "logos", "default", "placeholder", "favicon", "sprite", "avatar", "icon", "icons":
			return true
		}
	}
	return false
}
