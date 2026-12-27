package handlers

import (
	"mime"
	"net/http"
	"strings"
)

// maxJSONBodyBytes es el tope general de un cuerpo que no es una subida. Muchos endpoints ponen uno más chico; este
// cubre a los que no: sin él, un solo JSON de varios GB (también en el registro, sin sesión) entraba entero en memoria.
const maxJSONBodyBytes = 1 << 20

// limitBody corta los cuerpos más grandes que maxJSONBodyBytes. Las subidas multipart no: cada una tiene su tope.
func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || !strings.HasPrefix(mediaType, "multipart/") {
			r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
		}
		next.ServeHTTP(w, r)
	})
}
