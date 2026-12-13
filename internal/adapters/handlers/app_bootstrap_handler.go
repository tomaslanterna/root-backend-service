package handlers

import (
	"context"
	"log"
	"net/http"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// BootstrapUpcomingWindow: el bootstrap trae las fiestas con "voy" que empiezan dentro de esta ventana, para que la
// app nativa guarde sus geocercas aunque falten horas (una fiesta de la 01:00 cuando abrís la app a las 22:00).
const BootstrapUpcomingWindow = 24 * time.Hour

// AppHandler sirve GET /v1/app/bootstrap: lo que la app nativa pide una sola vez al abrirse, en paralelo con la
// carga de la página. Junta live-status, las próximas fiestas con "voy" y las puestas al día pendientes, así en
// los picos hay una request por apertura en vez de dos.
type AppHandler struct {
	events *EventHandler
	dance  ports.DanceService
}

func NewAppHandler(events *EventHandler, dance ports.DanceService) *AppHandler {
	return &AppHandler{events: events, dance: dance}
}

// Bootstrap: ?lat=&lng= opcionales (solo si el permiso de ubicación ya está dado) →
//
//	{"userId","serverTime","liveStatus":{…igual que /events/live-status…},
//	 "upcoming":[{"id","title","date","endDate","latitude","longitude","geofenceRadiusMeters"}],
//	 "catchUp":[{"eventId","title","countFrom","endsAt","steps"}]}
//
// Solo falla (500) si falla live-status; si fallan las próximas fiestas o las puestas al día, vienen vacías.
func (h *AppHandler) Bootstrap(w http.ResponseWriter, r *http.Request) {
	userID, ok := r.Context().Value(UserIDKey).(string)
	if !ok || userID == "" {
		respondWithError(w, http.StatusUnauthorized, "Usuario no autenticado")
		return
	}
	lat, lng, present, valid := parseLatLngQuery(r)
	if present && !valid {
		respondWithError(w, http.StatusBadRequest, "lat y lng deben ser números válidos")
		return
	}

	liveStatus, err := h.events.liveStatusBody(r.Context(), userID, present, lat, lng)
	if err != nil {
		log.Printf("bootstrap: live-status de %s: %v", userID, err)
		respondWithError(w, http.StatusInternalServerError, "Error obteniendo el estado en vivo")
		return
	}

	respondWithJSON(w, http.StatusOK, map[string]interface{}{
		"userId":     userID,
		"serverTime": time.Now().UTC().Format(time.RFC3339),
		"liveStatus": liveStatus,
		"upcoming":   h.upcoming(r.Context(), userID),
		"catchUp":    h.catchUps(r.Context(), userID),
	})
}

func (h *AppHandler) upcoming(ctx context.Context, userID string) []map[string]interface{} {
	out := []map[string]interface{}{}
	provider, ok := h.events.eventService.(interface {
		ListUpcomingGoingEvents(ctx context.Context, userID string, within time.Duration) ([]domain.Event, error)
	})
	if !ok {
		return out
	}
	events, err := provider.ListUpcomingGoingEvents(ctx, userID, BootstrapUpcomingWindow)
	if err != nil {
		log.Printf("bootstrap: próximas fiestas de %s: %v", userID, err)
		return out
	}
	for i := range events {
		e := &events[i]
		out = append(out, map[string]interface{}{
			"id":                   e.ID,
			"title":                e.Title,
			"date":                 e.Date,
			"endDate":              e.EndDate,
			"latitude":             e.Latitude,
			"longitude":            e.Longitude,
			"geofenceRadiusMeters": e.GeofenceRadiusMeters,
		})
	}
	return out
}

func (h *AppHandler) catchUps(ctx context.Context, userID string) []ports.DanceCatchUp {
	if h.dance == nil {
		return []ports.DanceCatchUp{}
	}
	items, err := h.dance.PendingCatchUps(ctx, userID)
	if err != nil {
		log.Printf("bootstrap: puestas al día de %s: %v", userID, err)
		return []ports.DanceCatchUp{}
	}
	if items == nil {
		return []ports.DanceCatchUp{}
	}
	return items
}
