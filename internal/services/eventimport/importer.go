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
// importer already read (within robots.txt). country is the event's country
// name ("Uruguay", "Argentina"), so a plain "$" is read in its currency.
type Tickets interface {
	Fetch(ctx context.Context, title, date, location, country, ticketURL, content string) (source string, tiers []Tier, err error)
}

// ArtistStore is optionally implemented by the Store: the names of artists
// already linked to root's events (which are all electronic), a signal for the
// genre filter.
type ArtistStore interface {
	KnownArtists(ctx context.Context) (map[string]bool, error)
}

type Options struct {
	DryRun        bool // verify everything, write nothing (no upload, no insert)
	AllowNoFlyer  bool
	AllowNoCoords bool
	Max           int // most events created per run
}

// Result is the outcome for one candidate.
type Result struct {
	Title   string
	Date    time.Time
	Venue   string
	Country string
	Site    string // where it was found: a site's name or "búsqueda web"
	Created bool
	ID      string
	Reason  string // why it was skipped
	Detail  string // what was found, for the report
	// GenreDiscarded is true when the genre filter left it out (Reason says why).
	GenreDiscarded bool
}

type Importer struct {
	Discoverer Discoverer // optional: web search with Gemini
	Sources    []Source   // sites read directly (ticket sellers, agendas)
	Classifier Classifier // settles the events the genre filter can't decide by their words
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
	for _, src := range i.Sources {
		found, err := src.List(ctx, w, known)
		if err != nil {
			i.problem("%s: %v", src.Name(), err)
		}
		for _, l := range found {
			queue = mergeListing(queue, l)
		}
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
				results = append(results, Result{Title: clean(c.Title, 140), Venue: clean(c.VenueName, 120), Country: c.Country, Site: "búsqueda web", Reason: err.Error()})
				continue
			}
			queue = mergeInto(queue, ev, c.Sources)
		}
	}

	// 3. Already stored or excluded on purpose: out before anything else is
	// spent on them (the same checks run again before each insert).
	fresh := queue[:0]
	for _, it := range queue {
		res := Result{Title: it.ev.Title, Date: it.ev.StartsAt, Venue: it.ev.VenueName, Country: it.ev.Country, Site: it.site()}
		var read []string
		for _, p := range it.read {
			read = append(read, p.FinalURL)
		}
		if x := exclusionFor(i.Excluded, it.ev, read...); x != nil {
			res.Reason = x.reason()
			results = append(results, res)
		} else if dup, with := duplicateOf(it, existing); dup {
			res.Reason = "ya existe: " + with
			results = append(results, res)
		} else {
			fresh = append(fresh, it)
		}
	}
	queue = fresh

	// 4. Only electronic music.
	var discarded []Result
	queue, discarded = i.electronic(ctx, queue)
	results = append(results, discarded...)
	sort.SliceStable(queue, func(a, b int) bool { return queue[a].ev.StartsAt.Before(queue[b].ev.StartsAt) })

	created := 0
	for _, it := range queue {
		res := Result{Title: it.ev.Title, Date: it.ev.StartsAt, Venue: it.ev.VenueName, Country: it.ev.Country, Site: it.site(), Detail: "género: " + it.genre}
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
			res.Created, res.ID, res.Detail = true, id, detail+"\n      género: "+it.genre
			existing = append(existing, Existing{ID: id, Title: it.ev.Title, Location: it.ev.VenueName, Date: it.ev.StartsAt, SourceURL: source, Country: it.ev.Country})
			created++
		}
		results = append(results, res)
	}
	return results, nil
}

// electronic applies the genre filter (genre.go) to every event found and
// returns the ones that are electronic music, and a result for each one left
// out ("descartado por género: …"). The doubtful ones go to the Classifier;
// if it fails or there is none, they are left out.
func (i *Importer) electronic(ctx context.Context, queue []*item) (keep []*item, discarded []Result) {
	var known func(string) bool
	if as, ok := i.Store.(ArtistStore); ok {
		names, err := as.KnownArtists(ctx)
		if err != nil {
			log.Printf("artistas conocidos: %v", err)
		} else {
			known = func(name string) bool { return names[normalize(name)] }
		}
	}
	discard := func(it *item, why string) {
		log.Printf("descartado por género: %q (%s): %s", it.ev.Title, it.site(), why)
		discarded = append(discarded, Result{Title: it.ev.Title, Date: it.ev.StartsAt, Venue: it.ev.VenueName, Country: it.ev.Country,
			Site: it.site(), Reason: "descartado por género: " + why, GenreDiscarded: true})
	}
	var doubtful []*item
	var inputs []GenreInput
	var checks []GenreCheck
	for _, it := range queue {
		in := it.genreInput()
		check := CheckGenre(in, known)
		switch {
		case check.Decided && check.Electronic:
			it.genre = fmt.Sprintf("electrónica (%d puntos: %s)", check.Score, check.Reason)
			keep = append(keep, it)
		case check.Decided:
			discard(it, check.Reason)
		default:
			doubtful = append(doubtful, it)
			inputs = append(inputs, in)
			checks = append(checks, check)
		}
	}
	if len(doubtful) == 0 {
		return keep, discarded
	}
	var verdicts []GenreVerdict
	if i.Classifier != nil {
		var err error
		if verdicts, err = i.Classifier.Classify(ctx, inputs); err != nil {
			i.problem("clasificando %d eventos dudosos: %v", len(doubtful), err)
			verdicts = nil
		}
	}
	for n, it := range doubtful {
		words := fmt.Sprintf("%d puntos: %s", checks[n].Score, checks[n].Reason)
		if n >= len(verdicts) {
			discard(it, "dudoso ("+words+") y sin clasificador")
			continue
		}
		v := verdicts[n]
		if v.accepted() {
			it.genre = fmt.Sprintf("electrónica según Gemini (confianza %d: %s; %s)", v.Confidence, v.Reason, words)
			keep = append(keep, it)
			continue
		}
		answer := "no es electrónica"
		if v.Electronic {
			answer = fmt.Sprintf("confianza %d < %d", v.Confidence, MinGeminiConfidence)
		}
		discard(it, fmt.Sprintf("dudoso (%s) y Gemini: %s (%s)", words, answer, firstNonEmpty(v.Reason, "sin motivo")))
	}
	log.Printf("género: %d de %d eventos son de música electrónica", len(keep), len(queue))
	return keep, discarded
}

// locate finds where an event is, trying in order the verified venue of that
// name (table venues), the site's own coordinates, another event at a venue of
// that name in the country, and OpenStreetMap
// asked with the city, the department or province and the country (an
// Argentine venue looked up without them lands on a namesake street in another
// city). A point outside the country, or far from the city or region the
// event's page names, is not used: the next source is tried. A point without
// a city or zone is completed by reverse geocoding.
func (i *Importer) locate(ctx context.Context, ev Event, site *Place, venues map[string]KnownVenue, country Country) *Place {
	fits := func(p Place, from string) bool {
		if !country.Contains(p.Lat, p.Lng) {
			log.Printf("%q: las coordenadas de %s (%.5f,%.5f) no están en %s; no se usan", ev.Title, from, p.Lat, p.Lng, country.Name)
			return false
		}
		if p.Department == "" {
			p.Department = zoneFor(country.Code, "", p.City, "", p.Lat, p.Lng, true)
		}
		if !pointFits(country.Code, ev, p) {
			log.Printf("%q: las coordenadas de %s (%.5f,%.5f, %s) no coinciden con %s; no se usan", ev.Title, from, p.Lat, p.Lng,
				firstNonEmpty(p.Department, "zona desconocida"), join(ev.City, ev.Region, ev.Address))
			return false
		}
		return true
	}
	var place *Place
	names := venueNames(ev.VenueName)
	for _, name := range names {
		// A person confirmed this point: it wins over whatever the ticket seller says.
		if known, ok := venues[venueKey(country.Code, name)]; ok && known.ID != "" {
			p := Place{Lat: known.Lat, Lng: known.Lng, City: known.City, Department: known.Department, VenueID: known.ID}
			if fits(p, "el lugar verificado "+name) {
				place = &p
				break
			}
		}
	}
	if place == nil && site != nil && fits(*site, "la página") {
		place = site
	}
	for _, name := range names {
		if place != nil {
			break
		}
		if known, ok := venues[venueKey(country.Code, name)]; ok && known.ID == "" {
			p := Place{Lat: known.Lat, Lng: known.Lng, City: known.City, Department: known.Department}
			if fits(p, "otro evento en "+name) {
				place = &p
			}
		}
	}
	for _, name := range names {
		if place != nil {
			break
		}
		found, err := i.Geocoder.Geocode(ctx, GeoQuery{Venue: name, Address: ev.Address, City: ev.City, Region: ev.Region, Country: country})
		if err != nil {
			log.Printf("geocodificando %q: %v", name, err)
			return nil
		}
		if found != nil && fits(*found, "OpenStreetMap") {
			place = found
		}
	}
	if place == nil {
		return nil
	}
	p := *place
	p.City = firstNonEmpty(p.City, ev.City)
	if p.Department == "" {
		p.Department = zoneFor(country.Code, ev.Region, p.City, ev.Address, p.Lat, p.Lng, true)
	}
	if rg, ok := i.Geocoder.(ReverseGeocoder); ok && (p.Department == "" || p.City == "") {
		if rev, err := rg.Reverse(ctx, p.Lat, p.Lng, country); err != nil {
			log.Printf("%q: geocodificación inversa de %.5f,%.5f: %v", ev.Title, p.Lat, p.Lng, err)
		} else if rev != nil {
			p.City = firstNonEmpty(p.City, rev.City)
			p.Department = firstNonEmpty(p.Department, rev.Department)
		}
	}
	return &p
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

	// 2. Coordinates (place.go): see locate.
	country := countryOrDefault(ev.Country)
	if unconfirmedVenue(ev.VenueName) {
		if !i.Options.AllowNoCoords {
			return "", "", "", fmt.Errorf("lugar sin confirmar (%q): no se puede ubicar", ev.VenueName)
		}
	} else if place := i.locate(ctx, ev, it.place, venues, country); place != nil {
		out.Place, out.HasPlace = *place, true
	} else if !i.Options.AllowNoCoords {
		return "", "", "", fmt.Errorf("no se pudo ubicar el venue %q", ev.VenueName)
	}

	// 3. Flyer: of every image the pages declare, the best usable one (flyer_image.go).
	var flyer []byte
	var mime, flyerURL string
	if best := i.pickFlyer(ctx, ev.Title, pages); best != nil {
		flyer, mime, flyerURL = best.Data, best.MIME, best.URL+" ("+best.Info.String()+")"
	}
	if flyer == nil && !i.Options.AllowNoFlyer {
		return "", "", "", fmt.Errorf("sin flyer utilizable")
	}

	// 4. Tickets, from the page we already read (within robots.txt).
	if ticketPage != nil {
		src, tiers, err := i.Tickets.Fetch(ctx, ev.Title, ev.StartsAt.Format("2006-01-02 15:04"), ev.VenueName, country.Name, out.TicketURL, ticketContent(ticketPage))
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
		pageCurrency := ""
		if ld := ticketPage.Event(); ld != nil {
			pageCurrency = ld.Currency
		}
		out.Tiers = fixCurrencies(out.Tiers, pageCurrency, out.TicketURL, country)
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
	sites   []string // where it was found
	// electronicSite: a site that only lists electronic music lists it.
	electronicSite bool
	category       string // the site's own category, if any
	genre          string // why the genre filter let it in, for the report
}

func (it *item) site() string { return strings.Join(it.sites, " + ") }

func (it *item) genreInput() GenreInput {
	return GenreInput{Title: it.ev.Title, Genre: it.ev.Genre, Description: it.ev.Description, Lineup: it.ev.Lineup,
		Category: it.category, Venue: it.ev.VenueName, Country: it.ev.Country, ElectronicSite: it.electronicSite}
}

// sameEvent reports whether two events found in this run are the same one.
// aPlace is a's coordinates, if known.
func sameEvent(a Event, aPlace *Place, b *item) bool {
	other := Existing{Title: b.ev.Title, Location: b.ev.VenueName, Date: b.ev.StartsAt, Country: b.ev.Country}
	if b.place != nil {
		other.Lat, other.Lng, other.HasPoint = b.place.Lat, b.place.Lng, true
	}
	if aPlace != nil {
		same, _ := duplicateNear(a, aPlace.Lat, aPlace.Lng, []Existing{other})
		return same
	}
	same, _ := Duplicate(a, "", []Existing{other})
	return same
}

// duplicateOf reports whether an item found in this run is already stored.
func duplicateOf(it *item, existing []Existing) (bool, string) {
	ev := it.ev
	for _, p := range it.read {
		if dup, with := Duplicate(ev, cleanURL(p.FinalURL), existing); dup {
			return true, with
		}
	}
	if it.place != nil {
		return duplicateNear(ev, it.place.Lat, it.place.Lng, existing)
	}
	return Duplicate(ev, "", existing)
}

// mergeListing adds an event read from a site. The same party sold on two
// sites (or listed on agendaelectronica.uy and sold on Entraste) is one item
// with both pages; the first site's data wins.
func mergeListing(queue []*item, l Listing) []*item {
	for _, it := range queue {
		if !sameEvent(l.Event, l.Place, it) {
			continue
		}
		it.read = append(it.read, l.Page)
		if it.place == nil {
			it.place = l.Place
		}
		if !contains(it.sites, l.Site) {
			it.sites = append(it.sites, l.Site)
		}
		it.electronicSite = it.electronicSite || l.Electronic
		it.category = firstNonEmpty(it.category, l.Category)
		fillEvent(&it.ev, l.Event)
		return queue
	}
	return append(queue, &item{ev: l.Event, read: []*Page{l.Page}, place: l.Place, sites: []string{l.Site},
		electronicSite: l.Electronic, category: l.Category})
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
	if ev.Region == "" {
		ev.Region = other.Region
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
		if !sameEvent(ev, nil, it) {
			continue
		}
		if !contains(it.sites, "búsqueda web") {
			it.sites = append(it.sites, "búsqueda web")
		}
		it.tickets = append(it.tickets, nonEmpty(ev.TicketURL)...)
		it.pages = append(it.pages, nonEmpty(ev.EventURL)...)
		it.sources = append(it.sources, sources...)
		fillEvent(&it.ev, ev)
		return queue
	}
	return append(queue, &item{ev: ev, tickets: nonEmpty(ev.TicketURL), pages: nonEmpty(ev.EventURL), sources: sources, sites: []string{"búsqueda web"}})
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
	"logintkt.com", "venti.com.ar", "allaccess.com.ar", "ticketek.com.ar", "livepass.com.ar", "tuentrada.com",
	"entradas.com.ar", "ticketportal.com.ar", "paseshow.com.ar",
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
	return fmt.Sprintf("fuente: %s\n      flyer: %s\n      lugar: %s · entradas: %s · lineup: %d", ev.SourceURL, firstNonEmpty(flyerURL, "—"), where, tiersSummary(ev.Tiers), len(ev.Lineup))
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
	// "/api/og/" and "/share/" are share cards a site draws for each event
	// (Sold Out, agendaelectronica.uy): the flyer shrunk onto a background.
	// "/artist/" and "/artists/" are the lineup's photos (Bombo preloads them
	// next to the flyer): square and often bigger, they'd win as the flyer.
	for _, marker := range []string{"og-image", "og_image", "/brand/", "banner-default", "opengraph-default", "/api/og/", "/share/", "/artist/", "/artists/"} {
		if strings.Contains(path, marker) {
			return true
		}
	}
	for _, word := range strings.FieldsFunc(path, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		switch word {
		case "logo", "logos", "wordmark", "isotipo", "default", "placeholder", "favicon", "sprite", "avatar", "icon", "icons":
			return true
		}
	}
	return false
}
