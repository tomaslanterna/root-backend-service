package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

func TestSkipsRequestDeadline(t *testing.T) {
	cases := []struct {
		name        string
		method      string
		path        string
		contentType string
		upgrade     string
		skip        bool
	}{
		{"chat websocket", http.MethodGet, "/v1/chats/ws", "", "websocket", true},
		{"chat websocket without upgrade header", http.MethodGet, "/v1/chats/ws", "", "", true},
		{"any websocket upgrade", http.MethodGet, "/v1/otro", "", "websocket", true},
		{"post image upload", http.MethodPost, "/v1/posts/image", "multipart/form-data; boundary=x", "", true},
		{"kyc document upload", http.MethodPost, "/v1/kyc/sessions/kyc_sess_1/document", "multipart/form-data; boundary=x", "", true},
		{"event image replace", http.MethodPatch, "/v1/events/123/image", "multipart/form-data; boundary=x", "", true},
		{"kyc submit (gemini)", http.MethodPost, "/v1/kyc/sessions/kyc_sess_1/submit", "", "", true},
		{"enhance text (gemini)", http.MethodPost, "/v1/ai/enhance-text", "application/json", "", true},
		{"events catalog", http.MethodGet, "/v1/events", "", "", false},
		{"multipart header on a GET does not skip", http.MethodGet, "/v1/events", "multipart/form-data; boundary=x", "", false},
		{"json post", http.MethodPost, "/v1/posts", "application/json", "", false},
		{"kyc status", http.MethodGet, "/v1/kyc/sessions/kyc_sess_1/status", "", "", false},
		{"path that only contains ws", http.MethodGet, "/v1/users/wsuser", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, nil)
			if tc.contentType != "" {
				r.Header.Set("Content-Type", tc.contentType)
			}
			if tc.upgrade != "" {
				r.Header.Set("Upgrade", tc.upgrade)
				r.Header.Set("Connection", "Upgrade")
			}
			if got := skipsRequestDeadline(r); got != tc.skip {
				t.Fatalf("skip=%v, want %v", got, tc.skip)
			}
		})
	}
}

func TestRequestDeadlineIsSetExceptForWebSocket(t *testing.T) {
	var hasDeadline bool
	handler := requestDeadline(time.Minute)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, hasDeadline = r.Context().Deadline()
		w.WriteHeader(http.StatusOK)
	}))
	for path, want := range map[string]bool{"/v1/events": true, "/v1/chats/ws": false} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if path == "/v1/chats/ws" {
			r.Header.Set("Upgrade", "websocket")
		}
		handler.ServeHTTP(httptest.NewRecorder(), r)
		if hasDeadline != want {
			t.Fatalf("%s: deadline=%v, want %v", path, hasDeadline, want)
		}
	}
}

func TestRequestDeadlineDisabledWithZero(t *testing.T) {
	handler := requestDeadline(0)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.Context().Deadline(); ok {
			t.Fatal("timeout 0 must not add a deadline")
		}
	}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/events", nil))
}

// waitForDeadline simula un handler esperando una conexión del pool: termina cuando vence el contexto.
func waitForDeadline(respond func(w http.ResponseWriter)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		if respond != nil {
			respond(w)
		}
	})
}

func TestRequestDeadlineAnswers503WhenTheDeadlineExpires(t *testing.T) {
	cases := []struct {
		name    string
		respond func(w http.ResponseWriter)
	}{
		{"handler answers a generic 500", func(w http.ResponseWriter) {
			respondWithError(w, http.StatusInternalServerError, "Error obteniendo eventos")
		}},
		{"handler answers a 500 from the afters api format", func(w http.ResponseWriter) {
			writeAPIError(w, fmt.Errorf("querying: %w", context.DeadlineExceeded))
		}},
		{"handler uses http.Error", func(w http.ResponseWriter) {
			http.Error(w, "boom", http.StatusBadGateway)
		}},
		{"handler writes nothing", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := httptest.NewRecorder()
			requestDeadline(10*time.Millisecond)(waitForDeadline(tc.respond)).ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/v1/events", nil))
			if res.Code != http.StatusServiceUnavailable {
				t.Fatalf("status %d, want 503", res.Code)
			}
			if res.Header().Get("Retry-After") == "" || !strings.HasPrefix(res.Header().Get("Content-Type"), "application/json") {
				t.Fatalf("missing retry headers: %v", res.Header())
			}
			var body ErrorResponse
			if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil || body.Status != "error" || body.Message != serviceBusyMessage {
				t.Fatalf("unexpected body %q (%v)", res.Body.String(), err)
			}
		})
	}
}

func TestRequestDeadlineKeepsOtherResponses(t *testing.T) {
	cases := []struct {
		name    string
		handler http.Handler
		want    int
	}{
		{"4xx after the deadline stays", waitForDeadline(func(w http.ResponseWriter) {
			respondWithError(w, http.StatusNotFound, "Evento no encontrado")
		}), http.StatusNotFound},
		{"500 before the deadline stays", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			respondWithError(w, http.StatusInternalServerError, "Error interno")
		}), http.StatusInternalServerError},
		{"success stays", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			respondWithJSON(w, http.StatusCreated, map[string]string{"id": "1"})
		}), http.StatusCreated},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := httptest.NewRecorder()
			requestDeadline(10*time.Millisecond)(tc.handler).ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/v1/events", nil))
			if res.Code != tc.want {
				t.Fatalf("status %d, want %d", res.Code, tc.want)
			}
		})
	}
}

func TestRequestDeadlineThroughTheRouterIsCompressedCorrectly(t *testing.T) {
	h, _, _, _ := newKycTestHandler()
	router := NewRouter(RouterConfig{KycHandler: h, RequestTimeout: time.Minute})
	res := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/health", nil)
	r.Header.Set("Accept-Encoding", "gzip")
	router.ServeHTTP(res, r)
	if res.Code != http.StatusOK || res.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("health through the deadline middleware: %d %v", res.Code, res.Header())
	}
}

// Si la base no contesta a tiempo al validar la sesión, la respuesta es 503: un 401 haría que la app cierre la sesión.
func TestAuthMiddlewareAnswers503WhenTheSessionCannotBeChecked(t *testing.T) {
	t.Setenv("JWT_SECRET", "session-test-secret")
	validate := ports.SessionValidator(func(context.Context, string, int64) error {
		return fmt.Errorf("%w: %w", domain.ErrSessionUnavailable, context.DeadlineExceeded)
	})
	endpoint := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	for name, handler := range map[string]http.Handler{
		"required": sessionValidationContext(validate)(AuthMiddleware(endpoint)),
		"optional": sessionValidationContext(validate)(OptionalAuthMiddleware(endpoint)),
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Authorization", "Bearer "+sessionTestJWT(t, 1, true))
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, r)
		if res.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s auth: status %d, want 503", name, res.Code)
		}
	}
}
