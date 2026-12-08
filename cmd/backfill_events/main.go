// backfill_events completes events already stored: a flyer for the upcoming
// ones that have none (empty, the shared placeholder or the old Unsplash photo)
// and the ticket page for the upcoming ones that have none. It never replaces
// a flyer or a ticket page set in the meantime (the UPDATE checks again).
//
// Flyers are looked for, in order, on the pages already stored for the event
// (its ticket page and source page), on agendaelectronica.uy, and with a web
// search (Gemini). Ticket pages come from a web search aimed at ticket sellers.
//
//	go build -o bin/backfill_events ./cmd/backfill_events
//	./bin/backfill_events --flyers --tickets --dry-run
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/joho/godotenv"

	"root-backend-service/internal/adapters/repository/postgres"
	"root-backend-service/internal/services/eventimport"
	s3service "root-backend-service/internal/services/s3"
)

func main() {
	flyers := flag.Bool("flyers", false, "look for the flyer of upcoming events without one")
	tickets := flag.Bool("tickets", false, "look for the ticket page of upcoming events without one")
	dryRun := flag.Bool("dry-run", false, "report what would change, write nothing")
	limit := flag.Int("limit", 0, "most events to process of each kind (0: all)")
	noSearch := flag.Bool("no-search", false, "flyers: don't use the Gemini web search, only stored pages and agendaelectronica.uy")
	unverified := flag.Bool("unverified-tickets", false, "tickets: also store pages that couldn't be read (the URL names the event)")
	model := flag.String("model", "gemini-2.5-flash", "Gemini model for the web search")
	flag.Parse()
	if !*flyers && !*tickets {
		log.Fatal("indicá --flyers, --tickets o ambos")
	}
	if err := godotenv.Overload(); err != nil {
		log.Println("No .env file found, using system environment variables")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	o := opts{flyers: *flyers, tickets: *tickets, dryRun: *dryRun, limit: *limit, noSearch: *noSearch, unverified: *unverified, model: *model}
	if err := run(ctx, o); err != nil {
		log.Fatalf("❌ backfill_events: %v", err)
	}
}

type opts struct {
	flyers, tickets, dryRun, noSearch, unverified bool
	limit                                         int
	model                                         string
}

func run(ctx context.Context, o opts) error {
	db, err := postgres.NewPostgresDB(os.Getenv("DATABASE_URL"))
	if err != nil {
		return fmt.Errorf("conectando a PostgreSQL: %w", err)
	}
	defer db.Close()
	store := &eventimport.SQLStore{DB: db}
	release, ok, err := store.Lock(ctx)
	if err != nil {
		return fmt.Errorf("tomando el lock: %w", err)
	}
	if !ok {
		log.Println("hay una importación en curso; salgo sin hacer nada")
		return nil
	}
	defer release()

	web := eventimport.NewWeb()
	imp := &eventimport.Importer{Pages: web, Store: store}
	var discoverer *eventimport.GeminiDiscoverer
	if apiKey := os.Getenv("GEMINI_API_KEY"); apiKey != "" {
		if discoverer, err = eventimport.NewGeminiDiscoverer(ctx, apiKey, o.model, web); err != nil {
			return err
		}
	} else if (o.flyers && !o.noSearch) || o.tickets {
		return fmt.Errorf("GEMINI_API_KEY no configurada (para flyers sin búsqueda usá --no-search)")
	}
	var s3 s3service.S3Service
	if !o.dryRun && o.flyers {
		if s3, err = s3service.NewS3Service(ctx); err != nil {
			return fmt.Errorf("configurando S3: %w", err)
		}
	}

	failures := 0
	if o.flyers {
		failures += backfillFlyers(ctx, o, store, imp, discoverer, eventimport.NewAgendaSource(web), s3)
	}
	if o.tickets {
		imp.Finder = eventimport.TicketPageFinder{D: discoverer}
		failures += backfillTickets(ctx, o, store, imp)
	}
	if failures > 0 {
		return fmt.Errorf("%d escrituras fallaron", failures)
	}
	return nil
}

func backfillFlyers(ctx context.Context, o opts, store *eventimport.SQLStore, imp *eventimport.Importer,
	discoverer *eventimport.GeminiDiscoverer, agenda *eventimport.AgendaSource, s3 s3service.S3Service) (failures int) {
	targets, err := store.WithoutFlyer(ctx)
	if err != nil {
		log.Print(err)
		return 1
	}
	if o.limit > 0 && len(targets) > o.limit {
		targets = targets[:o.limit]
	}
	found := 0
	for _, t := range targets {
		if ctx.Err() != nil {
			break
		}
		res, err := imp.FlyerFromPages(ctx, t.Event, t.Known)
		if err != nil {
			res, err = agenda.FindFlyer(ctx, t.Event)
		}
		if err != nil && !o.noSearch {
			search := *imp
			search.Finder = discoverer
			res, err = search.FindFlyer(ctx, t.Event)
		}
		if err != nil {
			fmt.Printf("✖ %s  %-40.40s  %v\n", t.StartsAt.Format("2006-01-02"), t.Title, err)
			continue
		}
		found++
		fmt.Printf("✔ %s  %-40.40s  %s\n      de %s\n", t.StartsAt.Format("2006-01-02"), t.Title, res.ImageURL, res.PageURL)
		if o.dryRun {
			continue
		}
		key := fmt.Sprintf("events/%d_%s.%s", time.Now().UnixNano(), eventimport.Slug(t.Title), eventimport.Extension(res.MIME))
		if _, err := s3.UploadToS3(ctx, bytes.NewReader(res.Data), key, res.MIME); err != nil {
			log.Printf("%q: subiendo flyer: %v", t.Title, err)
			failures++
			continue
		}
		if set, err := store.SetBanner(ctx, t.ID, key); err != nil {
			log.Printf("%q: guardando flyer: %v", t.Title, err)
			failures++
		} else if !set {
			log.Printf("%q: ya tenía flyer, no se cambió", t.Title)
		}
	}
	fmt.Printf("\nflyers: %d encontrados de %d eventos sin flyer\n", found, len(targets))
	return failures
}

func backfillTickets(ctx context.Context, o opts, store *eventimport.SQLStore, imp *eventimport.Importer) (failures int) {
	targets, err := store.WithoutTicket(ctx)
	if err != nil {
		log.Print(err)
		return 1
	}
	if o.limit > 0 && len(targets) > o.limit {
		targets = targets[:o.limit]
	}
	found := 0
	for _, t := range targets {
		if ctx.Err() != nil {
			break
		}
		res, err := imp.FindTicketPage(ctx, t.Event)
		if err == nil && !res.Verified && !o.unverified {
			err = fmt.Errorf("%s sin verificar (%s); usá --unverified-tickets para guardarla igual", res.URL, res.Evidence)
		}
		if err != nil {
			fmt.Printf("✖ %s  %-40.40s  %v\n", t.StartsAt.Format("2006-01-02"), t.Title, err)
			continue
		}
		found++
		fmt.Printf("✔ %s  %-40.40s  %s\n      %s\n", t.StartsAt.Format("2006-01-02"), t.Title, res.URL, res.Evidence)
		if o.dryRun {
			continue
		}
		if set, err := store.SetTicket(ctx, t.ID, res.URL); err != nil {
			log.Printf("%q: guardando entradas: %v", t.Title, err)
			failures++
		} else if !set {
			log.Printf("%q: ya tenía entradas, no se cambió", t.Title)
		}
	}
	fmt.Printf("\nentradas: %d encontradas de %d eventos sin página de entradas\n", found, len(targets))
	return failures
}
