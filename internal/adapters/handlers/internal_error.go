package handlers

import (
	"log"
	"net/http"
)

// respondWithInternalError responde 500 con un mensaje genérico y deja el detalle del error en el log.
// Los errores internos (SQL, red, servicios externos) no se devuelven al cliente: pueden exponer
// nombres de tablas, consultas o configuración, y a quien usa la app no le sirven.
func respondWithInternalError(w http.ResponseWriter, r *http.Request, message string, err error) {
	log.Printf("%s %s: %s: %v", r.Method, r.URL.Path, message, err)
	respondWithError(w, http.StatusInternalServerError, message)
}
