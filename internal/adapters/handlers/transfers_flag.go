package handlers

import (
	"errors"
	"net/http"
	"os"
	"strings"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// La reventa de entradas (transfers) está en desarrollo (Mercado Pago con split, ver
// docs de root-web-app: plan-transferencias-mp-split.md). Quién la ve lo decide TRANSFERS_ENABLED, sin tocar código:
//
//	sin definir o "admin"            → solo users.role = 'ADMIN' (lo de hoy, mientras se construye)
//	"true", "1", "yes", "si", "all"  → todos
//	"false", "0", "no", "off"        → nadie
//
// Para quien no la ve, los endpoints responden 404 como si no existieran. El rol se lee de la base en cada pedido
// (ViewerAccess), así un ADMIN nuevo la ve sin volver a iniciar sesión. El webhook de MercadoPago no pasa por acá:
// si quedara algún pago en curso, se sigue registrando.

// TransfersMode dice quién puede usar la reventa de entradas.
type TransfersMode string

const (
	TransfersOff       TransfersMode = "off"
	TransfersAdminOnly TransfersMode = "admin"
	TransfersEveryone  TransfersMode = "all"
)

// TransfersAccessMode lee TRANSFERS_ENABLED. Un valor que no reconoce cuenta como "admin": nunca abre a todos por error.
func TransfersAccessMode() TransfersMode {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("TRANSFERS_ENABLED"))) {
	case "true", "1", "yes", "si", "sí", "all":
		return TransfersEveryone
	case "false", "0", "no", "off":
		return TransfersOff
	}
	return TransfersAdminOnly
}

// requireTransfersAccess responde 404 en los endpoints de transfers a quien no los puede usar. Va después de
// AuthMiddleware (necesita el usuario del JWT).
func requireTransfersAccess(access ports.ViewerAccessRepository) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch TransfersAccessMode() {
			case TransfersEveryone:
				next.ServeHTTP(w, r)
				return
			case TransfersOff:
				respondTransfersUnavailable(w)
				return
			}
			userID, _ := r.Context().Value(UserIDKey).(string)
			if userID == "" || access == nil {
				respondTransfersUnavailable(w)
				return
			}
			viewer, err := access.ViewerAccess(r.Context(), userID)
			if err != nil && !errors.Is(err, domain.ErrUserNotFound) {
				writeAPIError(w, err)
				return
			}
			if err != nil || viewer.Unavailable || !viewer.IsAdmin() {
				respondTransfersUnavailable(w)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func respondTransfersUnavailable(w http.ResponseWriter) {
	respondWithJSON(w, http.StatusNotFound, map[string]string{"error": "Esta función todavía no está disponible"})
}
