package handlers

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"strings"
	"time"
)

// DefaultRequestTimeout es el deadline por pedido si HTTP_REQUEST_TIMEOUT no dice otra cosa.
const DefaultRequestTimeout = 15 * time.Second

// serviceBusyMessage: el pedido no se pudo atender a tiempo (pool de la base lleno, base lenta). Se puede reintentar.
const serviceBusyMessage = "Hay mucha demanda en este momento. Probá de nuevo en unos segundos."

// respondServiceBusy responde 503 con el formato de error general ({"status":"error","message":...}).
func respondServiceBusy(w http.ResponseWriter) {
	w.Header().Del("Content-Length")
	w.Header().Set("Retry-After", "5")
	respondWithError(w, http.StatusServiceUnavailable, serviceBusyMessage)
}

// skipsRequestDeadline dice qué pedidos no llevan el deadline general:
//   - WebSocket (/v1/chats/ws y cualquier Upgrade): la conexión dura horas;
//   - subidas multipart (posts, eventos, avatar, KYC, afters, flyers, CSV): desde datos móviles tardan más que el
//     deadline solo en llegar; ya tienen tope de tamaño (MaxBytesReader) y el ReadTimeout del servidor;
//   - endpoints que llaman a Gemini con su propio timeout más largo: /v1/kyc/sessions/{id}/submit (25 s) y
//     /v1/ai/enhance-text (20 s). La búsqueda de entradas con IA corre en segundo plano con su propio contexto.
func skipsRequestDeadline(r *http.Request) bool {
	if r.Header.Get("Upgrade") != "" {
		return true
	}
	path := strings.TrimSuffix(r.URL.Path, "/")
	if strings.HasSuffix(path, "/ws") {
		return true
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err == nil && strings.HasPrefix(mediaType, "multipart/") {
			return true
		}
	}
	if path == "/v1/ai/enhance-text" {
		return true
	}
	if strings.HasPrefix(path, "/v1/kyc/sessions/") && strings.HasSuffix(path, "/submit") {
		return true
	}
	return false
}

// requestDeadline pone un deadline al contexto de cada pedido (salvo los de skipsRequestDeadline). Las consultas
// a la base usan ese contexto: si el pool está lleno, la espera por una conexión termina en el deadline en vez de
// colgar el pedido hasta el WriteTimeout.
//
// Si el deadline venció y el handler respondió un error 5xx (o no respondió nada), se cambia por un 503
// reintentable con el formato de error del proyecto: el handler no sabe que el error fue un timeout y respondería
// un 500 genérico. Las respuestas exitosas y los 4xx pasan sin tocar.
func requestDeadline(timeout time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if timeout <= 0 {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if skipsRequestDeadline(r) {
				next.ServeHTTP(w, r)
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), timeout)
			defer cancel()
			dw := &deadlineWriter{ResponseWriter: w, ctx: ctx}
			next.ServeHTTP(dw, r.WithContext(ctx))
			if !dw.wroteHeader && deadlineExpired(ctx) {
				dw.wroteHeader = true
				respondServiceBusy(w)
			}
		})
	}
}

func deadlineExpired(ctx context.Context) bool {
	return errors.Is(ctx.Err(), context.DeadlineExceeded)
}

// deadlineWriter cambia un 5xx escrito después del deadline por el 503 de respondServiceBusy.
type deadlineWriter struct {
	http.ResponseWriter
	ctx         context.Context
	wroteHeader bool
	discard     bool
}

func (w *deadlineWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	if code >= http.StatusInternalServerError && deadlineExpired(w.ctx) {
		w.discard = true
		respondServiceBusy(w.ResponseWriter)
		return
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *deadlineWriter) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.discard {
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap deja que http.ResponseController llegue al writer original (Flush, deadlines).
func (w *deadlineWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
