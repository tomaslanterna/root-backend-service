package handlers

import (
	"net/http"

	"github.com/go-chi/chi/v5/middleware"
)

// compressedContentTypes: solo respuestas de texto. Las imágenes (medallas, flyers) ya vienen comprimidas.
var compressedContentTypes = []string{"application/json", "text/plain", "text/html"}

// compressResponses comprime con gzip/deflate las respuestas JSON cuando el cliente lo acepta
// (Accept-Encoding). El JSON de listados (fiestas, posts, rankings) baja a una fracción de su tamaño, que
// importa en datos móviles. El WebSocket del chat (Upgrade) pasa sin tocar.
func compressResponses() func(http.Handler) http.Handler {
	compress := middleware.Compress(5, compressedContentTypes...)
	return func(next http.Handler) http.Handler {
		compressed := compress(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Upgrade") != "" {
				next.ServeHTTP(w, r)
				return
			}
			compressed.ServeHTTP(w, r)
		})
	}
}
