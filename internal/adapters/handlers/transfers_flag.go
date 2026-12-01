package handlers

import (
	"net/http"
	"os"
	"strings"
)

// La reventa de entradas (transfers) queda apagada para el lanzamiento: la lógica sigue en el código y se
// prende con TRANSFERS_ENABLED=true, sin tocar código. Apagada, los endpoints responden 404 como si no
// existieran. El webhook de MercadoPago no pasa por acá: si quedara algún pago en curso, se sigue registrando.

// TransfersEnabled indica si la reventa de entradas está habilitada.
func TransfersEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("TRANSFERS_ENABLED"))) {
	case "true", "1", "yes", "si", "sí":
		return true
	}
	return false
}

// requireTransfersEnabled responde 404 en los endpoints de transfers mientras la función esté apagada.
func requireTransfersEnabled(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !TransfersEnabled() {
			respondWithJSON(w, http.StatusNotFound, map[string]string{"error": "Esta función todavía no está disponible"})
			return
		}
		next.ServeHTTP(w, r)
	})
}
