package event

import (
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

type EventService struct {
	eventRepo        ports.EventRepository
	artistRepo       ports.ArtistRepository
	aiTicketService  ports.AiTicketService
	moderatorService ports.ContentModerationService
	notifications    ports.NotificationPublisher
	// ticketRefreshes marca los eventos con una búsqueda de entradas en curso, para no lanzar una
	// llamada a Gemini por cada visita mientras la primera todavía no guardó el resultado.
	ticketRefreshes sync.Map
	// ticketRetryAt: desde cuándo se puede volver a buscar las entradas de un evento cuya búsqueda falló.
	ticketRetryAt sync.Map
	// catalog guarda unos segundos la parte pública de GET /v1/events y /featured. nil = sin caché (ver UseCatalogCache).
	catalog *catalogCache
}

// ticketRefreshTimeout corta la búsqueda de entradas en segundo plano si Gemini no responde.
const ticketRefreshTimeout = 2 * time.Minute

func NewEventService(eventRepo ports.EventRepository, artistRepo ports.ArtistRepository, aiTicketService ports.AiTicketService, moderatorService ports.ContentModerationService, publishers ...ports.NotificationPublisher) ports.EventService {
	service := &EventService{
		eventRepo:        eventRepo,
		artistRepo:       artistRepo,
		aiTicketService:  aiTicketService,
		moderatorService: moderatorService,
	}
	if len(publishers) > 0 {
		service.notifications = publishers[0]
	}
	return service
}

// UseCatalogCache activa la caché del catálogo (GET /v1/events y /v1/events/featured) por ttl, con hasta maxEntries
// combinaciones de filtros. ttl <= 0 la deja apagada. false si service no es de este paquete.
func UseCatalogCache(service ports.EventService, ttl time.Duration, maxEntries int) bool {
	s, ok := service.(*EventService)
	if !ok {
		return false
	}
	if ttl <= 0 {
		s.catalog = nil
		return true
	}
	s.catalog = newCatalogCache(ttl, maxEntries)
	return true
}

// GetFeaturedEvents no tiene datos por persona (el orden por intereses lo hace el handler sobre la copia), así que
// con la caché activa la lista entera sale de la caché.
func (s *EventService) GetFeaturedEvents(ctx context.Context, country string) ([]domain.Event, error) {
	if s.catalog == nil {
		return s.eventRepo.GetFeaturedEvents(ctx, country)
	}
	page, err := s.catalog.get(ctx, featuredCacheKey(country), func(ctx context.Context) (catalogPage, error) {
		events, err := s.eventRepo.GetFeaturedEvents(ctx, country)
		return catalogPage{events: events, total: len(events)}, err
	})
	if err != nil {
		return nil, err
	}
	return cloneEvents(page.events), nil
}

// GetEvents con la caché activa: la página (eventos, contadores y total) se carga sin usuario y se comparte; el
// userRsvp de quien pide se completa aparte con una consulta por los ids de la página.
func (s *EventService) GetEvents(ctx context.Context, filter domain.EventFilter, currentUserID string) ([]domain.Event, int, error) {
	if s.catalog == nil {
		return s.eventRepo.GetEvents(ctx, filter, currentUserID)
	}
	page, err := s.catalog.get(ctx, eventsCacheKey(filter), func(ctx context.Context) (catalogPage, error) {
		// Sin usuario: la copia compartida nunca lleva datos de una persona.
		events, total, err := s.eventRepo.GetEvents(ctx, filter, "")
		return catalogPage{events: events, total: total}, err
	})
	if err != nil {
		return nil, 0, err
	}
	events := cloneEvents(page.events)
	if err := s.applyUserRSVPs(ctx, events, currentUserID); err != nil {
		return nil, 0, err
	}
	return events, page.total, nil
}

// GetEventZones sale de la misma caché que el catálogo: las zonas cambian cuando cambian los eventos.
func (s *EventService) GetEventZones(ctx context.Context, country string) ([]domain.EventZone, error) {
	if s.catalog == nil {
		return s.eventRepo.GetEventZones(ctx, country)
	}
	page, err := s.catalog.get(ctx, zonesCacheKey(country), func(ctx context.Context) (catalogPage, error) {
		zones, err := s.eventRepo.GetEventZones(ctx, country)
		return catalogPage{zones: zones}, err
	})
	if err != nil {
		return nil, err
	}
	return page.zones, nil
}

// applyUserRSVPs completa userRsvp de quien pide (events ya es una copia propia del pedido).
func (s *EventService) applyUserRSVPs(ctx context.Context, events []domain.Event, userID string) error {
	if userID == "" || len(events) == 0 {
		return nil
	}
	ids := make([]string, len(events))
	for i := range events {
		ids[i] = events[i].ID
	}
	rsvps, err := s.eventRepo.GetUserRSVPs(ctx, userID, ids)
	if err != nil {
		return fmt.Errorf("reading user rsvps: %w", err)
	}
	for i := range events {
		if status, ok := rsvps[events[i].ID]; ok {
			events[i].UserRSVP = &status
		}
	}
	return nil
}

func (s *EventService) GetEventByID(ctx context.Context, id string, currentUserID string) (*domain.Event, error) {
	event, err := s.eventRepo.GetEventByID(ctx, id, currentUserID)
	if err != nil {
		return nil, err
	}

	// Fetch lineup (con el id canónico: id puede ser el slug)
	lineup, err := s.artistRepo.GetEventLineup(ctx, event.ID)
	if err == nil && len(lineup) > 0 {
		event.Artists = lineup
	}

	// Ticket TTL Cache Logic
	now := time.Now()
	needsUpdate := event.TicketInfoFetched == nil || now.Sub(*event.TicketInfoFetched) > time.Hour
	// Un evento terminado ya no vende. Y después de un error se espera: ticket_info_fetched_at no cambia, así que cada
	// visita volvía a bajar la página y a llamar a Gemini.
	if needsUpdate && (now.After(event.EndsAt()) || s.ticketRetryPending(event.ID, now)) {
		needsUpdate = false
	}

	if needsUpdate && event.TicketURL != nil && *event.TicketURL != "" && s.aiTicketService != nil {
		if _, running := s.ticketRefreshes.LoadOrStore(event.ID, struct{}{}); !running {
			// Lanzamos la búsqueda de IA en background para no bloquear la respuesta
			country := ""
			if event.Country != nil {
				country = *event.Country
			}
			go s.refreshTicketInfo(event.ID, event.Title, event.Date.Format("2006-01-02"), event.Location, *event.TicketURL, country)
		}
	}

	return event, nil
}

// ticketRetryAfter es cuánto se espera después de una búsqueda de entradas que falló.
const ticketRetryAfter = 30 * time.Minute

func (s *EventService) ticketRetryPending(eventID string, now time.Time) bool {
	value, ok := s.ticketRetryAt.Load(eventID)
	if !ok {
		return false
	}
	if now.Before(value.(time.Time)) {
		return true
	}
	s.ticketRetryAt.Delete(eventID)
	return false
}

// refreshTicketInfo busca las entradas con IA y las guarda. Corre en segundo plano, con tope de tiempo.
// Cada lote queda con una moneda ISO según la regla del importador (domain.FixTicketCurrencies): Gemini copia el
// "USD" que Venti pone en Punta del Este junto a montos en pesos argentinos.
func (s *EventService) refreshTicketInfo(eventID, title, dateStr, location, ticketURL, country string) {
	defer s.ticketRefreshes.Delete(eventID)
	ctx, cancel := context.WithTimeout(context.Background(), ticketRefreshTimeout)
	defer cancel()

	ticketData, err := s.aiTicketService.FetchEventTickets(ctx, title, dateStr, location, "", ticketURL)
	if err != nil {
		log.Printf("Error fetching tickets from Gemini for event %s: %v", eventID, err)
		s.ticketRetryAt.Store(eventID, time.Now().Add(ticketRetryAfter))
		return
	}
	if ticketData == nil {
		s.ticketRetryAt.Store(eventID, time.Now().Add(ticketRetryAfter))
		return
	}
	// La ticketera sale del link de entradas del evento: Source puede ser un nombre ("Passline").
	tiers := domain.FixTicketCurrencies(ticketData.TicketTiers, "", ticketURL, domain.CountryCurrency(country))
	if err := s.eventRepo.UpdateEventTicketInfo(ctx, eventID, tiers, ticketData.Source); err != nil {
		log.Printf("Error updating ticket info in DB for event %s: %v", eventID, err)
	}
}

func (s *EventService) RSVPEvent(ctx context.Context, userID, eventID, status string) (int, int, string, error) {
	going, notGoing, current, err := s.eventRepo.RSVPEvent(ctx, userID, eventID, status)
	if err == nil && status != "going" && s.notifications != nil {
		_ = s.notifications.CancelEventReminders(ctx, userID, eventID)
	}
	return going, notGoing, current, err
}

// ClearRSVP quita el "voy"/"no voy". Sin "voy" ya no hay recordatorios del evento para esa persona.
func (s *EventService) ClearRSVP(ctx context.Context, userID, eventID string) (int, int, error) {
	going, notGoing, err := s.eventRepo.ClearRSVP(ctx, userID, eventID)
	if err == nil && s.notifications != nil {
		_ = s.notifications.CancelEventReminders(ctx, userID, eventID)
	}
	return going, notGoing, err
}

func (s *EventService) GetFollowedGoingAttendees(ctx context.Context, eventID string, currentUserID string, limit, offset int) ([]domain.Attendee, int, error) {
	return s.eventRepo.GetFollowedGoingAttendees(ctx, eventID, currentUserID, limit, offset)
}

func (s *EventService) GetEventComments(ctx context.Context, eventID, viewerID string, limit, offset int) ([]domain.EventComment, int, error) {
	return s.eventRepo.GetEventComments(ctx, eventID, viewerID, limit, offset)
}

func (s *EventService) CreateEventComment(ctx context.Context, eventID string, authorID string, content string) (*domain.EventComment, error) {
	if s.moderatorService != nil {
		if err := s.moderatorService.ValidateContent(ctx, content); err != nil {
			return nil, err
		}
	}
	comment, err := s.eventRepo.CreateEventComment(ctx, eventID, authorID, content)
	if err == nil && comment != nil && s.notifications != nil {
		_ = s.notifications.NotifyEventComment(ctx, authorID, eventID, comment.ID)
	}
	return comment, err
}

func (s *EventService) GetPendingSurveys(ctx context.Context, userID string) ([]domain.Event, error) {
	return s.eventRepo.GetPendingSurveys(ctx, userID)
}

func (s *EventService) GetUserEvents(ctx context.Context, username string) ([]domain.Event, error) {
	return s.eventRepo.GetUserEvents(ctx, username)
}

func (s *EventService) GetLiveEventStatus(ctx context.Context, userID string, lat, lng float64) (*domain.Event, int, error) {
	return s.eventRepo.GetLiveEventStatus(ctx, userID, lat, lng)
}

func (s *EventService) GetTodayGoingEvent(ctx context.Context, userID string) (*domain.Event, error) {
	if repo, ok := s.eventRepo.(interface {
		GetTodayGoingEvent(ctx context.Context, userID string) (*domain.Event, error)
	}); ok {
		return repo.GetTodayGoingEvent(ctx, userID)
	}
	return nil, nil
}

// ListUpcomingGoingEvents: fiestas con "voy" en curso o que empiezan dentro de `within` (ver el repositorio).
// (nil, nil) si el repositorio no lo ofrece.
func (s *EventService) ListUpcomingGoingEvents(ctx context.Context, userID string, within time.Duration) ([]domain.Event, error) {
	if repo, ok := s.eventRepo.(interface {
		ListUpcomingGoingEvents(ctx context.Context, userID string, within time.Duration) ([]domain.Event, error)
	}); ok {
		return repo.ListUpcomingGoingEvents(ctx, userID, within)
	}
	return nil, nil
}

// GetDanceArrival: la llegada de userID a la fiesta, desde cuándo cuentan sus pasos y cuántos tiene guardados (ver
// el repositorio). (nil, nil) si no llegó o si el repositorio no lo ofrece.
func (s *EventService) GetDanceArrival(ctx context.Context, userID, eventID string) (*domain.DanceArrival, error) {
	if repo, ok := s.eventRepo.(interface {
		GetDanceArrival(ctx context.Context, userID, eventID string) (*domain.DanceArrival, error)
	}); ok {
		return repo.GetDanceArrival(ctx, userID, eventID)
	}
	return nil, nil
}

func (s *EventService) UpdateEventBanner(ctx context.Context, id string, banner string) error {
	if strings.TrimSpace(id) == "" || strings.TrimSpace(banner) == "" {
		return fmt.Errorf("id y banner son obligatorios")
	}
	if err := s.eventRepo.UpdateEventBanner(ctx, id, banner); err != nil {
		return err
	}
	s.catalog.invalidate()
	return nil
}

func (s *EventService) BulkCreateFromCSV(ctx context.Context, file io.Reader) (int, error) {
	reader := csv.NewReader(file)
	reader.Comma = ','
	reader.LazyQuotes = true
	reader.TrimLeadingSpace = true
	// Filas con distinta cantidad de columnas (sin descripción o sin banner) se aceptan: abajo se
	// completan los campos opcionales y se saltean las que no traen los cinco básicos. Sin esto,
	// encoding/csv cortaba toda la importación en la primera fila más corta que la cabecera.
	reader.FieldsPerRecord = -1

	// Leer cabeceras y omitir
	_, err := reader.Read()
	if err != nil {
		return 0, fmt.Errorf("reading CSV header: %w", err)
	}

	records, err := reader.ReadAll()
	if err != nil {
		return 0, fmt.Errorf("reading CSV rows: %w", err)
	}

	var events []domain.Event
	for _, record := range records {
		if len(record) < 5 {
			continue // Omitir si faltan los campos básicos
		}

		// Fecha_Hora,Nombre,Nombre del lugar,Latitud,Longitud,descripcion,bannerImage,Pais,Zona
		// Pais (UY o AR) y Zona (la opción del filtro de ubicación) son opcionales.
		dateStr := strings.TrimSpace(record[0])
		title := strings.TrimSpace(record[1])
		location := strings.TrimSpace(record[2])
		latStr := strings.TrimSpace(record[3])
		lngStr := strings.TrimSpace(record[4])

		desc := ""
		banner := ""
		if len(record) > 5 {
			desc = strings.TrimSpace(record[5])
		}
		if len(record) > 6 {
			banner = strings.TrimSpace(record[6])
		}

		countryStr, zone := "", ""
		if len(record) > 7 {
			countryStr = record[7]
		}
		if len(record) > 8 {
			zone = strings.TrimSpace(record[8])
		}

		// Remover posibles comillas dobles de la exportacion
		desc = strings.Trim(desc, "\"")
		banner = strings.Trim(banner, "\"")

		parsedDate, err := time.Parse("2006-01-02 15:04:05", dateStr)
		if err != nil {
			log.Printf("Invalid date %s for event %s, skipping", dateStr, title)
			continue
		}

		// Un país desconocido no se carga: caería en el listado del país equivocado.
		country, ok := domain.ParseEventCountry(countryStr)
		if !ok {
			log.Printf("Invalid country %q for event %s, skipping", countryStr, title)
			continue
		}
		var department *string
		if zone != "" {
			department = &zone
		}

		var lat, lng *float64
		if latStr != "" && latStr != "-" {
			latStr = strings.ReplaceAll(latStr, ",", ".")
			if parsedLat, err := strconv.ParseFloat(latStr, 64); err == nil {
				lat = &parsedLat
			}
		}

		if lngStr != "" && lngStr != "-" {
			lngStr = strings.ReplaceAll(lngStr, ",", ".")
			if parsedLng, err := strconv.ParseFloat(lngStr, 64); err == nil {
				lng = &parsedLng
			}
		}

		event := domain.Event{
			Title:              title,
			Date:               parsedDate,
			Location:           location,
			Country:            &country,
			Department:         department,
			Latitude:           lat,
			Longitude:          lng,
			Description:        desc,
			CinematicBannerURL: banner,
			Lineup:             []string{}, // Lineup como array vacío según lo pedido
			IsFree:             false,
			IsFeatured:         false,
		}
		events = append(events, event)
	}

	err = s.eventRepo.BulkCreateEvents(ctx, events)
	if err == nil {
		s.catalog.invalidate()
	}
	return len(events), err
}
