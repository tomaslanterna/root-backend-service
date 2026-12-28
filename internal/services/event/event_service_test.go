package event

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// Tests del servicio de eventos: caché de entradas (búsqueda con IA en segundo plano), lineup,
// RSVP y recordatorios, comentarios moderados, banner y carga masiva por CSV.

type fakeEventRepo struct {
	ports.EventRepository
	mu           sync.Mutex
	event        *domain.Event
	getErr       error
	ticketCalls  chan ticketUpdate
	rsvpErr      error
	clearErr     error
	commentErr   error
	commentCalls int
	banner       [2]string
	bulk         []domain.Event
	bulkErr      error
}

type ticketUpdate struct {
	id     string
	tiers  []domain.TicketTier
	source *string
}

func (f *fakeEventRepo) GetEventByID(context.Context, string, string) (*domain.Event, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	copied := *f.event
	return &copied, nil
}

func (f *fakeEventRepo) UpdateEventTicketInfo(_ context.Context, id string, tiers []domain.TicketTier, source *string) error {
	f.ticketCalls <- ticketUpdate{id: id, tiers: tiers, source: source}
	return nil
}

func (f *fakeEventRepo) RSVPEvent(_ context.Context, _, _, status string) (int, int, string, error) {
	return 3, 1, status, f.rsvpErr
}

func (f *fakeEventRepo) ClearRSVP(context.Context, string, string) (int, int, error) {
	return 2, 1, f.clearErr
}

func (f *fakeEventRepo) CreateEventComment(_ context.Context, eventID, authorID, content string) (*domain.EventComment, error) {
	f.mu.Lock()
	f.commentCalls++
	f.mu.Unlock()
	if f.commentErr != nil {
		return nil, f.commentErr
	}
	return &domain.EventComment{ID: "c1", Content: content}, nil
}

func (f *fakeEventRepo) UpdateEventBanner(_ context.Context, id, banner string) error {
	f.banner = [2]string{id, banner}
	return nil
}

func (f *fakeEventRepo) BulkCreateEvents(_ context.Context, events []domain.Event) error {
	f.bulk = events
	return f.bulkErr
}

type fakeArtistRepo struct {
	lineup   []domain.EventArtist
	err      error
	askedFor string
}

func (f *fakeArtistRepo) GetEventLineup(_ context.Context, eventID string) ([]domain.EventArtist, error) {
	f.askedFor = eventID
	return f.lineup, f.err
}
func (f *fakeArtistRepo) InitSchema(context.Context) error { return nil }

type fakeTicketAI struct {
	calls  chan []string
	result *ports.TicketInfoResult
	err    error
}

func (f *fakeTicketAI) FetchEventTickets(_ context.Context, title, date, location, country, ticketURL string) (*ports.TicketInfoResult, error) {
	f.calls <- []string{title, date, location, country, ticketURL}
	return f.result, f.err
}

type fakeModerator struct{ err error }

func (f fakeModerator) ValidateContent(context.Context, string) error { return f.err }

type fakeEventPublisher struct {
	ports.NotificationPublisher
	cancelled []string
	comments  []string
}

func (f *fakeEventPublisher) CancelEventReminders(_ context.Context, userID, eventID string) error {
	f.cancelled = append(f.cancelled, userID+":"+eventID)
	return nil
}

func (f *fakeEventPublisher) NotifyEventComment(_ context.Context, authorID, eventID, commentID string) error {
	f.comments = append(f.comments, authorID+":"+eventID+":"+commentID)
	return nil
}

func ticketURL(s string) *string { return &s }

func newTestEvent() *domain.Event {
	return &domain.Event{ID: "event-uuid", Title: "Fiesta", Location: "Montevideo", Date: time.Date(2099, 12, 5, 23, 0, 0, 0, time.UTC)}
}

func TestGetEventByIDUsesCanonicalIDForLineup(t *testing.T) {
	repo := &fakeEventRepo{event: newTestEvent()}
	artists := &fakeArtistRepo{lineup: []domain.EventArtist{{}}}
	svc := NewEventService(repo, artists, nil, nil)
	event, err := svc.GetEventByID(context.Background(), "fiesta-slug", "viewer")
	if err != nil {
		t.Fatalf("GetEventByID: %v", err)
	}
	if artists.askedFor != "event-uuid" {
		t.Fatalf("el lineup se pidió con %q, debería usar el id canónico", artists.askedFor)
	}
	if len(event.Artists) != 1 {
		t.Fatalf("lineup no asignado: %+v", event.Artists)
	}
}

func TestGetEventByIDIgnoresLineupErrors(t *testing.T) {
	repo := &fakeEventRepo{event: newTestEvent()}
	svc := NewEventService(repo, &fakeArtistRepo{err: errors.New("db down")}, nil, nil)
	if _, err := svc.GetEventByID(context.Background(), "event-uuid", ""); err != nil {
		t.Fatalf("un error del lineup no debería romper el detalle: %v", err)
	}
}

func TestGetEventByIDPropagatesNotFound(t *testing.T) {
	repo := &fakeEventRepo{getErr: errors.New("not found")}
	if _, err := NewEventService(repo, &fakeArtistRepo{}, nil, nil).GetEventByID(context.Background(), "x", ""); err == nil {
		t.Fatal("se esperaba error")
	}
}

func TestGetEventByIDRefreshesStaleTicketInfoInBackground(t *testing.T) {
	source := "Passline"
	price := 800.0
	ai := &fakeTicketAI{calls: make(chan []string, 1), result: &ports.TicketInfoResult{
		Source:      &source,
		TicketTiers: []domain.TicketTier{{Name: "General", Price: &price, Currency: "UYU"}},
	}}
	stale := time.Now().Add(-2 * time.Hour)
	ev := newTestEvent()
	ev.TicketURL = ticketURL("https://tickets.example.com/fiesta")
	ev.TicketInfoFetched = &stale
	repo := &fakeEventRepo{event: ev, ticketCalls: make(chan ticketUpdate, 1)}

	if _, err := NewEventService(repo, &fakeArtistRepo{}, ai, nil).GetEventByID(context.Background(), "fiesta-slug", ""); err != nil {
		t.Fatalf("GetEventByID: %v", err)
	}
	select {
	case call := <-ai.calls:
		want := []string{"Fiesta", "2099-12-05", "Montevideo", "", "https://tickets.example.com/fiesta"}
		if strings.Join(call, "|") != strings.Join(want, "|") {
			t.Fatalf("FetchEventTickets recibió %v, se esperaba %v", call, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no se buscaron las entradas")
	}
	select {
	case update := <-repo.ticketCalls:
		if update.id != "event-uuid" || len(update.tiers) != 1 || update.source == nil || *update.source != "Passline" {
			t.Fatalf("UpdateEventTicketInfo inesperado: %+v", update)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no se guardaron las entradas")
	}
}

func TestTicketRefreshFixesVentiPesosMarkedAsDollars(t *testing.T) {
	price, usd := 226875.0, 60.0
	ai := &fakeTicketAI{calls: make(chan []string, 1), result: &ports.TicketInfoResult{
		TicketTiers: []domain.TicketTier{
			{Name: "General", Price: &price, Currency: "USD"}, // pesos argentinos marcados USD
			{Name: "Mesa", Price: &usd, Currency: "USD"},      // un precio en dólares creíble
			{Name: "Anticipada", Price: &usd, Currency: "$"},
		},
	}}
	ev := newTestEvent()
	ev.TicketURL = ticketURL("https://venti.live/evento/artbat-mind-against-mariano-mellino")
	uy := domain.CountryUruguay
	ev.Country = &uy
	repo := &fakeEventRepo{event: ev, ticketCalls: make(chan ticketUpdate, 1)}
	if _, err := NewEventService(repo, &fakeArtistRepo{}, ai, nil).GetEventByID(context.Background(), "event-uuid", ""); err != nil {
		t.Fatalf("GetEventByID: %v", err)
	}
	<-ai.calls
	select {
	case update := <-repo.ticketCalls:
		got := []string{update.tiers[0].Currency, update.tiers[1].Currency, update.tiers[2].Currency}
		if strings.Join(got, ",") != "ARS,USD,ARS" {
			t.Fatalf("monedas %v, se esperaba ARS,USD,ARS", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no se guardaron las entradas")
	}
}

func TestGetEventByIDSkipsTicketRefresh(t *testing.T) {
	fresh := time.Now().Add(-10 * time.Minute)
	cases := map[string]func(*domain.Event){
		"terminado": func(e *domain.Event) {
			e.TicketURL = ticketURL("https://t.example")
			e.Date = time.Now().Add(-72 * time.Hour)
		},
		"info reciente": func(e *domain.Event) { e.TicketURL = ticketURL("https://t.example"); e.TicketInfoFetched = &fresh },
		"sin link":      func(e *domain.Event) {},
		"link vacío":    func(e *domain.Event) { e.TicketURL = ticketURL("") },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			ev := newTestEvent()
			mutate(ev)
			ai := &fakeTicketAI{calls: make(chan []string, 1)}
			repo := &fakeEventRepo{event: ev, ticketCalls: make(chan ticketUpdate, 1)}
			if _, err := NewEventService(repo, &fakeArtistRepo{}, ai, nil).GetEventByID(context.Background(), "x", ""); err != nil {
				t.Fatal(err)
			}
			select {
			case <-ai.calls:
				t.Fatal("no debería buscar entradas")
			case <-time.After(100 * time.Millisecond):
			}
		})
	}
}

func TestGetEventByIDDoesNotSaveWhenTicketLookupFails(t *testing.T) {
	ev := newTestEvent()
	ev.TicketURL = ticketURL("https://t.example")
	ai := &fakeTicketAI{calls: make(chan []string, 1), err: errors.New("gemini down")}
	repo := &fakeEventRepo{event: ev, ticketCalls: make(chan ticketUpdate, 1)}
	if _, err := NewEventService(repo, &fakeArtistRepo{}, ai, nil).GetEventByID(context.Background(), "x", ""); err != nil {
		t.Fatal(err)
	}
	<-ai.calls
	select {
	case <-repo.ticketCalls:
		t.Fatal("no debería guardar nada si la búsqueda falló")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestRSVPCancelsRemindersUnlessGoing(t *testing.T) {
	for _, tc := range []struct {
		status     string
		err        error
		wantCancel bool
	}{
		{"going", nil, false},
		{"not_going", nil, true},
		{"not_going", errors.New("db down"), false},
	} {
		pub := &fakeEventPublisher{}
		svc := NewEventService(&fakeEventRepo{rsvpErr: tc.err}, &fakeArtistRepo{}, nil, nil, pub)
		going, notGoing, current, err := svc.RSVPEvent(context.Background(), "u1", "e1", tc.status)
		if (err != nil) != (tc.err != nil) {
			t.Fatalf("%s: error = %v", tc.status, err)
		}
		if tc.err == nil && (going != 3 || notGoing != 1 || current != tc.status) {
			t.Fatalf("%s: conteos inesperados %d %d %q", tc.status, going, notGoing, current)
		}
		if got := len(pub.cancelled) == 1; got != tc.wantCancel {
			t.Fatalf("%s (err=%v): canceló recordatorios = %v", tc.status, tc.err, got)
		}
	}
}

func TestClearRSVPCancelsReminders(t *testing.T) {
	pub := &fakeEventPublisher{}
	svc := NewEventService(&fakeEventRepo{}, &fakeArtistRepo{}, nil, nil, pub)
	if _, _, err := svc.ClearRSVP(context.Background(), "u1", "e1"); err != nil {
		t.Fatal(err)
	}
	if len(pub.cancelled) != 1 || pub.cancelled[0] != "u1:e1" {
		t.Fatalf("recordatorios cancelados: %v", pub.cancelled)
	}

	pub = &fakeEventPublisher{}
	svc = NewEventService(&fakeEventRepo{clearErr: errors.New("db down")}, &fakeArtistRepo{}, nil, nil, pub)
	if _, _, err := svc.ClearRSVP(context.Background(), "u1", "e1"); err == nil || len(pub.cancelled) != 0 {
		t.Fatalf("con error no debería cancelar: err=%v cancelados=%v", err, pub.cancelled)
	}
}

func TestRSVPWorksWithoutPublisher(t *testing.T) {
	svc := NewEventService(&fakeEventRepo{}, &fakeArtistRepo{}, nil, nil)
	if _, _, _, err := svc.RSVPEvent(context.Background(), "u1", "e1", "not_going"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.ClearRSVP(context.Background(), "u1", "e1"); err != nil {
		t.Fatal(err)
	}
}

func TestCreateEventCommentIsModeratedAndNotifies(t *testing.T) {
	repo := &fakeEventRepo{}
	pub := &fakeEventPublisher{}
	blocked := NewEventService(repo, &fakeArtistRepo{}, nil, fakeModerator{err: domain.ErrContentPolicyViolation}, pub)
	if _, err := blocked.CreateEventComment(context.Background(), "e1", "u1", "texto"); !errors.Is(err, domain.ErrContentPolicyViolation) {
		t.Fatalf("se esperaba ErrContentPolicyViolation, vino %v", err)
	}
	if repo.commentCalls != 0 || len(pub.comments) != 0 {
		t.Fatal("un comentario bloqueado no se guarda ni se notifica")
	}

	svc := NewEventService(repo, &fakeArtistRepo{}, nil, fakeModerator{}, pub)
	comment, err := svc.CreateEventComment(context.Background(), "e1", "u1", "qué fiesta")
	if err != nil || comment == nil || comment.ID != "c1" {
		t.Fatalf("CreateEventComment: %+v %v", comment, err)
	}
	if len(pub.comments) != 1 || pub.comments[0] != "u1:e1:c1" {
		t.Fatalf("notificaciones: %v", pub.comments)
	}

	repo.commentErr = errors.New("db down")
	pub.comments = nil
	if _, err := svc.CreateEventComment(context.Background(), "e1", "u1", "hola"); err == nil || len(pub.comments) != 0 {
		t.Fatalf("con error no debería notificar: err=%v notifs=%v", err, pub.comments)
	}
}

func TestUpdateEventBannerRequiresIDAndBanner(t *testing.T) {
	repo := &fakeEventRepo{}
	svc := NewEventService(repo, &fakeArtistRepo{}, nil, nil)
	for _, args := range [][2]string{{"", "b.jpg"}, {"e1", "  "}} {
		if err := svc.UpdateEventBanner(context.Background(), args[0], args[1]); err == nil {
			t.Fatalf("se esperaba error para %q", args)
		}
	}
	if repo.banner != ([2]string{}) {
		t.Fatal("no debería llegar al repositorio")
	}
	if err := svc.UpdateEventBanner(context.Background(), "e1", "events/e1.jpg"); err != nil || repo.banner != [2]string{"e1", "events/e1.jpg"} {
		t.Fatalf("UpdateEventBanner: %v %v", err, repo.banner)
	}
}

func TestBulkCreateFromCSVParsesRowsAndSkipsInvalidOnes(t *testing.T) {
	csv := strings.Join([]string{
		"Fecha_Hora,Nombre,Lugar,Latitud,Longitud,descripcion,bannerImage",
		`2026-12-05 23:00:00,Fiesta Uno,Club,"-34,9011","-56,1645","Una noche larga",https://img.example/1.jpg`,
		`2026-12-06 22:00:00,Fiesta Dos,Parque,-,-,,`,
		`05/12/2026,Fecha mala,Club,0,0,,`,
	}, "\n")
	repo := &fakeEventRepo{}
	n, err := NewEventService(repo, &fakeArtistRepo{}, nil, nil).BulkCreateFromCSV(context.Background(), strings.NewReader(csv))
	if err != nil {
		t.Fatalf("BulkCreateFromCSV: %v", err)
	}
	if n != 2 || len(repo.bulk) != 2 {
		t.Fatalf("se esperaban 2 eventos, vinieron %d (%+v)", n, repo.bulk)
	}
	first, second := repo.bulk[0], repo.bulk[1]
	if first.Title != "Fiesta Uno" || first.Location != "Club" || first.Description != "Una noche larga" ||
		first.CinematicBannerURL != "https://img.example/1.jpg" || !first.Date.Equal(time.Date(2026, 12, 5, 23, 0, 0, 0, time.UTC)) {
		t.Fatalf("primer evento inesperado: %+v", first)
	}
	if first.Latitude == nil || *first.Latitude != -34.9011 || first.Longitude == nil || *first.Longitude != -56.1645 {
		t.Fatalf("coordenadas con coma decimal mal leídas: %v %v", first.Latitude, first.Longitude)
	}
	if first.Lineup == nil || len(first.Lineup) != 0 {
		t.Fatalf("lineup debería ser [] y no nil: %#v", first.Lineup)
	}
	if second.Latitude != nil || second.Longitude != nil || second.Description != "" {
		t.Fatalf("segundo evento inesperado: %+v", second)
	}
}

func TestBulkCreateFromCSVReadsCountryAndZone(t *testing.T) {
	csv := strings.Join([]string{
		"Fecha_Hora,Nombre,Lugar,Latitud,Longitud,descripcion,bannerImage,Pais,Zona",
		"2026-12-12 23:00:00,Con todo,Crobar,0,0,d,b,ar, CABA y GBA ",
		"2026-12-12 23:00:00,Formato viejo,Club,0,0,d,b",
		"2026-12-12 23:00:00,Sin zona,Club,0,0,d,b,UY,",
		"2026-12-12 23:00:00,Otro país,Club,0,0,d,b,BR,Río",
	}, "\n")
	repo := &fakeEventRepo{}
	n, err := NewEventService(repo, &fakeArtistRepo{}, nil, nil).BulkCreateFromCSV(context.Background(), strings.NewReader(csv))
	if err != nil || n != 3 {
		t.Fatalf("se esperaban 3 eventos (el de otro país se saltea): %d %v", n, err)
	}
	if e := repo.bulk[0]; *e.Country != "AR" || e.Department == nil || *e.Department != "CABA y GBA" {
		t.Fatalf("país o zona mal leídos: %+v", e)
	}
	for _, e := range repo.bulk[1:] {
		if *e.Country != "UY" || e.Department != nil {
			t.Fatalf("sin país es Uruguay y sin zona queda vacía: %+v", e)
		}
	}
}

func TestBulkCreateFromCSVErrors(t *testing.T) {
	svc := NewEventService(&fakeEventRepo{}, &fakeArtistRepo{}, nil, nil)
	if _, err := svc.BulkCreateFromCSV(context.Background(), strings.NewReader("")); err == nil {
		t.Fatal("un CSV vacío debería fallar")
	}
	failing := &fakeEventRepo{bulkErr: errors.New("db down")}
	_, err := NewEventService(failing, &fakeArtistRepo{}, nil, nil).BulkCreateFromCSV(context.Background(),
		strings.NewReader("h\n2026-12-05 23:00:00,Fiesta,Club,0,0"))
	if err == nil {
		t.Fatal("se esperaba el error del repositorio")
	}
}

// blockingTicketAI no responde hasta que se cierre release, para simular una búsqueda lenta.
type blockingTicketAI struct {
	calls   chan struct{}
	release chan struct{}
}

func (b *blockingTicketAI) FetchEventTickets(context.Context, string, string, string, string, string) (*ports.TicketInfoResult, error) {
	b.calls <- struct{}{}
	<-b.release
	return &ports.TicketInfoResult{}, nil
}

func TestGetEventByIDLaunchesOneTicketLookupAtATimePerEvent(t *testing.T) {
	ev := newTestEvent()
	ev.TicketURL = ticketURL("https://t.example")
	ai := &blockingTicketAI{calls: make(chan struct{}, 10), release: make(chan struct{})}
	repo := &fakeEventRepo{event: ev, ticketCalls: make(chan ticketUpdate, 10)}
	svc := NewEventService(repo, &fakeArtistRepo{}, ai, nil)

	for i := 0; i < 5; i++ {
		if _, err := svc.GetEventByID(context.Background(), "x", ""); err != nil {
			t.Fatal(err)
		}
	}
	<-ai.calls
	select {
	case <-ai.calls:
		t.Fatal("cinco visitas seguidas no deberían lanzar más de una búsqueda de entradas")
	case <-time.After(100 * time.Millisecond):
	}
	close(ai.release)
	select {
	case <-repo.ticketCalls:
	case <-time.After(2 * time.Second):
		t.Fatal("no se guardó el resultado")
	}

	// Terminada la primera, una visita nueva puede volver a buscar (la info sigue vieja en el fake).
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := svc.GetEventByID(context.Background(), "x", ""); err != nil {
			t.Fatal(err)
		}
		select {
		case <-ai.calls:
			return
		case <-time.After(20 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatal("después de terminar la búsqueda debería poder lanzarse otra")
		}
	}
}

func TestGetEventByIDWithoutTicketServiceDoesNotPanic(t *testing.T) {
	ev := newTestEvent()
	ev.TicketURL = ticketURL("https://t.example")
	svc := NewEventService(&fakeEventRepo{event: ev}, &fakeArtistRepo{}, nil, nil)
	if _, err := svc.GetEventByID(context.Background(), "x", ""); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
}

func TestBulkCreateFromCSVAcceptsRowsWithoutOptionalColumns(t *testing.T) {
	csv := strings.Join([]string{
		"Fecha_Hora,Nombre,Lugar,Latitud,Longitud,descripcion,bannerImage",
		`2026-12-05 23:00:00,Completa,Club,0,0,Desc,https://img.example/1.jpg`,
		`2026-12-06 22:00:00,Sin banner,Club,0,0,Solo descripción`,
		`2026-12-07 21:00:00,Sin opcionales,Club,0,0`,
		`2026-12-08 21:00:00,Le faltan básicos,Club`,
	}, "\n")
	repo := &fakeEventRepo{}
	n, err := NewEventService(repo, &fakeArtistRepo{}, nil, nil).BulkCreateFromCSV(context.Background(), strings.NewReader(csv))
	if err != nil {
		t.Fatalf("filas más cortas que la cabecera no deberían cortar la importación: %v", err)
	}
	if n != 3 {
		t.Fatalf("se esperaban 3 eventos, vinieron %d", n)
	}
	if repo.bulk[1].Description != "Solo descripción" || repo.bulk[1].CinematicBannerURL != "" || repo.bulk[2].Description != "" {
		t.Fatalf("campos opcionales mal leídos: %+v", repo.bulk)
	}
}
