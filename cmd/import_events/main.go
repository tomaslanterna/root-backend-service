// import_events finds upcoming electronic-music events in Uruguay and
// Argentina and adds them to the events table. It reads agendas and ticket
// sellers directly (sitemaps, lists and schema.org data, see
// eventimport.DefaultSources), then searches the web with Gemini for the rest.
// Only electronic music gets in: the genre filter (eventimport/genre.go)
// discards the rest and says why.
//
// It runs once and exits (exit code 1 if a site, a search, an upload or an
// insert failed). In production a systemd timer on the EC2 runs it on Mondays
// and Thursdays at 06:00 Uruguay time (deploy/systemd/). By hand:
//
//	go build -o bin/import_events ./cmd/import_events
//	./bin/import_events --dry-run
//
// --dry-run verifies everything but writes nothing (no S3, no insert, no lock):
// it lists what would be created and what is discarded and why. It still reads
// the database (to skip what is already stored) and calls Gemini.
//
//	./bin/import_events --dry-run --country AR --no-search
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // the Docker image (distroless) has no zoneinfo: America/Montevideo comes from here

	"github.com/joho/godotenv"

	"root-backend-service/internal/adapters/repository/postgres"
	"root-backend-service/internal/core/domain"
	aiservice "root-backend-service/internal/services/ai"
	"root-backend-service/internal/services/eventimport"
	s3service "root-backend-service/internal/services/s3"
)

type s3Uploader struct{ s3 s3service.S3Service }

func (u s3Uploader) Upload(ctx context.Context, key, contentType string, data []byte) error {
	_, err := u.s3.UploadToS3(ctx, bytes.NewReader(data), key, contentType)
	return err
}

func (u s3Uploader) Delete(ctx context.Context, key string) error {
	deleter, ok := u.s3.(interface {
		DeleteObject(ctx context.Context, key string) error
	})
	if !ok {
		return fmt.Errorf("el servicio de S3 no puede borrar archivos")
	}
	return deleter.DeleteObject(ctx, key)
}

// ticketAdapter lets the importer reuse the app's Gemini ticket reader on the
// content of a page the importer already read.
type ticketAdapter struct {
	gemini *aiservice.GeminiClient
	usage  *eventimport.GeminiUsage // the reader doesn't report tokens: they are estimated
}

// ticketPromptChars is about the length of the ticket reader's instructions.
const ticketPromptChars = 2500

func (t ticketAdapter) Fetch(ctx context.Context, title, date, location, country, ticketURL, content string) (string, []eventimport.Tier, error) {
	t.usage.AddEstimated(ticketPromptChars + len(content))
	info, err := aiservice.ExtractTickets(ctx, t.gemini, title, date, location, country, ticketURL, content)
	if err != nil {
		return "", nil, err
	}
	source := ""
	if info.Source != nil {
		source = *info.Source
	}
	tiers := make([]eventimport.Tier, 0, len(info.TicketTiers))
	for _, t := range info.TicketTiers {
		// Las cortesías no se guardan; los canjes sí, y se muestran sin precio.
		if domain.IsCourtesyTier(t.Name) {
			continue
		}
		tiers = append(tiers, eventimport.Tier{Name: t.Name, Price: t.Price, Currency: t.Currency, SoldOut: t.SoldOut, FewRemaining: t.FewRemaining})
	}
	return source, tiers, nil
}

func main() {
	days := flag.Int("days", 60, "how many days ahead to search")
	maxCreate := flag.Int("max", 40, "most events to create in one run")
	dryRun := flag.Bool("dry-run", false, "verify everything but write nothing to the database or S3")
	allowNoFlyer := flag.Bool("allow-no-flyer", false, "create events even when no flyer could be found")
	allowNoCoords := flag.Bool("allow-no-coords", false, "create events even when the venue could not be located")
	regions := flag.String("regions", "", "comma-separated regions to search instead of the defaults, e.g. \"Montevideo\" (needs --country)")
	country := flag.String("country", "all", "countries to cover: UY, AR or all")
	model := flag.String("model", "gemini-2.5-flash", "Gemini model used for search and extraction")
	noSearch := flag.Bool("no-search", false, "skip the Gemini web search: only read the sites listed in DefaultSources")
	noSources := flag.Bool("no-sources", false, "skip the sites read directly: only search the web with Gemini")
	flag.Parse()
	if err := godotenv.Overload(); err != nil {
		log.Println("No .env file found, using system environment variables")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg := config{days: *days, maxCreate: *maxCreate, dryRun: *dryRun, allowNoFlyer: *allowNoFlyer, allowNoCoords: *allowNoCoords,
		model: *model, regions: *regions, noSearch: *noSearch, noSources: *noSources, country: *country}
	if err := run(ctx, cfg); err != nil {
		log.Fatalf("❌ import_events: %v", err)
	}
}

type config struct {
	days, maxCreate                     int
	dryRun, allowNoFlyer, allowNoCoords bool
	model, regions, country             string
	noSearch, noSources                 bool
}

// countries reads --country.
func countries(flagValue string) ([]eventimport.Country, error) {
	if v := strings.ToUpper(strings.TrimSpace(flagValue)); v == "" || v == "ALL" {
		return eventimport.Countries, nil
	}
	var out []eventimport.Country
	for _, code := range strings.Split(flagValue, ",") {
		c, ok := eventimport.CountryByCode(code)
		if !ok {
			return nil, fmt.Errorf("--country: %q no es UY, AR ni all", code)
		}
		out = append(out, c)
	}
	return out, nil
}

func run(ctx context.Context, cfg config) error {
	days, maxCreate, dryRun, model, regions := cfg.days, cfg.maxCreate, cfg.dryRun, cfg.model, cfg.regions
	covered, err := countries(cfg.country)
	if err != nil {
		return err
	}
	if regions != "" && len(covered) != 1 {
		return fmt.Errorf("--regions necesita un solo país (--country UY o --country AR)")
	}
	var codes []string
	for _, c := range covered {
		codes = append(codes, c.Code)
	}
	apiKey := os.Getenv("GEMINI_API_KEY")
	if apiKey == "" {
		return fmt.Errorf("GEMINI_API_KEY no configurada")
	}
	db, err := postgres.NewPostgresDB(os.Getenv("DATABASE_URL"))
	if err != nil {
		return fmt.Errorf("conectando a PostgreSQL: %w", err)
	}
	defer db.Close()
	store := &eventimport.SQLStore{DB: db}

	// A dry run writes nothing, so it doesn't take the lock: it never stops the
	// scheduled run from starting.
	if !dryRun {
		release, ok, err := store.Lock(ctx)
		if err != nil {
			return fmt.Errorf("tomando el lock: %w", err)
		}
		if !ok {
			log.Println("otra importación está en curso; salgo sin hacer nada")
			return nil
		}
		defer release()
	}

	web := eventimport.NewWeb()
	discoverer, err := eventimport.NewGeminiDiscoverer(ctx, apiKey, model, web)
	if err != nil {
		return err
	}
	discoverer.Countries = covered
	if regions != "" {
		discoverer.Regions = strings.Split(regions, ",")
	}
	imp := &eventimport.Importer{
		Classifier: eventimport.GeminiClassifier{D: discoverer},
		Finder:     discoverer,
		Geocoder:   eventimport.NewNominatim(),
		Pages:      web,
		Tickets:    ticketAdapter{gemini: aiservice.NewGeminiClient(apiKey), usage: discoverer.Usage},
		Store:      store,
		Excluded:   eventimport.DefaultExcluded,
		Options:    eventimport.Options{DryRun: dryRun, AllowNoFlyer: cfg.allowNoFlyer, AllowNoCoords: cfg.allowNoCoords, Max: maxCreate},
	}
	if !cfg.noSearch {
		imp.Discoverer = discoverer
	}
	if !cfg.noSources {
		imp.Sources = eventimport.DefaultSources(web, codes...)
	}
	if !dryRun {
		s3, err := s3service.NewS3Service(ctx)
		if err != nil {
			return fmt.Errorf("configurando S3: %w", err)
		}
		imp.Uploader = s3Uploader{s3}
	}

	today := time.Now().In(eventimport.Montevideo) // Buenos Aires has the same date: both are UTC-3
	from := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC)
	window := eventimport.Window{From: from, To: from.AddDate(0, 0, days)}
	log.Printf("buscando eventos de %s entre %s y %s (dry-run=%v)", strings.Join(codes, " y "), window.From.Format("2006-01-02"), window.To.Format("2006-01-02"), dryRun)

	// Every run ends saying what it asked of Gemini, also when it fails.
	defer func() { fmt.Printf("\n%s\n", discoverer.Usage.Summary()) }()

	results, err := imp.Run(ctx, window)
	if err != nil {
		return err
	}
	report(os.Stdout, results, dryRun)
	if problems := imp.Problems(); len(problems) > 0 {
		fmt.Printf("\n%d problemas:\n", len(problems))
		for _, p := range problems {
			fmt.Printf("  - %s\n", p)
		}
		return fmt.Errorf("la corrida terminó con %d problemas", len(problems))
	}
	return nil
}

// report prints every candidate, then a summary per country: how many would
// be (or were) created, how many the genre filter discarded and why, and the
// other reasons.
func report(out io.Writer, results []eventimport.Result, dryRun bool) {
	verb := "creados"
	if dryRun {
		verb = "se crearían"
	}
	for _, code := range []string{"UY", "AR", ""} {
		var rows []eventimport.Result
		for _, r := range results {
			if r.Country == code || (code == "" && r.Country != "UY" && r.Country != "AR") {
				rows = append(rows, r)
			}
		}
		if len(rows) == 0 {
			continue
		}
		fmt.Fprintf(out, "\n===== %s =====\n", firstNonEmpty(code, "sin país"))
		created, genre := 0, 0
		reasons := map[string]int{}
		for _, r := range rows {
			when := "                "
			if !r.Date.IsZero() {
				when = r.Date.Format("2006-01-02 15:04")
			}
			switch {
			case r.Created:
				created++
				fmt.Fprintf(out, "✔ %s  %-40.40s  %s  [%s] (%s)\n      %s\n", when, r.Title, r.Venue, r.ID, r.Site, r.Detail)
			case r.GenreDiscarded:
				genre++
				fmt.Fprintf(out, "♫ %s  %-40.40s  %s  (%s) → %s\n", when, r.Title, r.Venue, r.Site, r.Reason)
			default:
				reasons[reasonKind(r.Reason)]++
				fmt.Fprintf(out, "✖ %s  %-40.40s  %s  (%s) → %s\n", when, r.Title, r.Venue, r.Site, r.Reason)
			}
		}
		fmt.Fprintf(out, "\n%s: %d encontrados · %d %s · %d descartados por género", firstNonEmpty(code, "sin país"), len(rows), created, verb, genre)
		for kind, n := range reasons {
			fmt.Fprintf(out, " · %d %s", n, kind)
		}
		fmt.Fprintln(out)
	}
}

// reasonKind groups skip reasons for the summary ("ya existe: X" → "ya existe").
func reasonKind(reason string) string {
	if i := strings.IndexAny(reason, ":("); i > 0 {
		return strings.TrimSpace(reason[:i])
	}
	return reason
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
