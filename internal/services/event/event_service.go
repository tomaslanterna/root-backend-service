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

func (s *EventService) GetFeaturedEvents(ctx context.Context, country string) ([]domain.Event, error) {
	return s.eventRepo.GetFeaturedEvents(ctx, country)
}

func (s *EventService) GetEvents(ctx context.Context, filter domain.EventFilter, currentUserID string) ([]domain.Event, int, error) {
	return s.eventRepo.GetEvents(ctx, filter, currentUserID)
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

	if needsUpdate && event.TicketURL != nil && *event.TicketURL != "" && s.aiTicketService != nil {
		if _, running := s.ticketRefreshes.LoadOrStore(event.ID, struct{}{}); !running {
			// Lanzamos la búsqueda de IA en background para no bloquear la respuesta
			go s.refreshTicketInfo(event.ID, event.Title, event.Date.Format("2006-01-02"), event.Location, *event.TicketURL)
		}
	}

	return event, nil
}

// refreshTicketInfo busca las entradas con IA y las guarda. Corre en segundo plano, con tope de tiempo.
func (s *EventService) refreshTicketInfo(eventID, title, dateStr, location, ticketURL string) {
	defer s.ticketRefreshes.Delete(eventID)
	ctx, cancel := context.WithTimeout(context.Background(), ticketRefreshTimeout)
	defer cancel()

	ticketData, err := s.aiTicketService.FetchEventTickets(ctx, title, dateStr, location, "", ticketURL)
	if err != nil {
		log.Printf("Error fetching tickets from Gemini for event %s: %v", eventID, err)
		return
	}
	if ticketData == nil {
		return
	}
	if err := s.eventRepo.UpdateEventTicketInfo(ctx, eventID, ticketData.TicketTiers, ticketData.Source); err != nil {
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

func (s *EventService) UpdateEventBanner(ctx context.Context, id string, banner string) error {
	if strings.TrimSpace(id) == "" || strings.TrimSpace(banner) == "" {
		return fmt.Errorf("id y banner son obligatorios")
	}
	return s.eventRepo.UpdateEventBanner(ctx, id, banner)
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

		// Fecha_Hora;Nombre;Nombre del lugar;Latitud;Longitud;descripcion;bannerImage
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

		// Remover posibles comillas dobles de la exportacion
		desc = strings.Trim(desc, "\"")
		banner = strings.Trim(banner, "\"")

		parsedDate, err := time.Parse("2006-01-02 15:04:05", dateStr)
		if err != nil {
			log.Printf("Invalid date %s for event %s, skipping", dateStr, title)
			continue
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
	return len(events), err
}
