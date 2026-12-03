package kyc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"syscall"
	"testing"

	"google.golang.org/api/googleapi"
	"root-backend-service/internal/services/ai"
)

type httpStatusError struct{ code int }

func (e httpStatusError) Error() string {
	return fmt.Sprintf("operation error S3: GetObject, https response error StatusCode: %d", e.code)
}
func (e httpStatusError) HTTPStatusCode() int { return e.code }

func TestIsTransientError(t *testing.T) {
	wrap := func(err error) error { return fmt.Errorf("error generando contenido con Gemini: %w", err) }
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"gemini quota 429", wrap(&googleapi.Error{Code: http.StatusTooManyRequests}), true},
		{"gemini 500", wrap(&googleapi.Error{Code: http.StatusInternalServerError}), true},
		{"gemini 503", wrap(&googleapi.Error{Code: http.StatusServiceUnavailable}), true},
		{"gemini 400 bad request", wrap(&googleapi.Error{Code: http.StatusBadRequest}), false},
		{"gemini 403 key rejected", wrap(&googleapi.Error{Code: http.StatusForbidden}), false},
		{"deadline", wrap(context.DeadlineExceeded), true},
		{"canceled", wrap(context.Canceled), true},
		{"gemini not configured", ai.ErrGeminiNotConfigured, true},
		{"network url error", wrap(&url.Error{Op: "Post", URL: "https://generativelanguage.googleapis.com", Err: errors.New("dial tcp: i/o timeout")}), true},
		{"dns error", wrap(&net.DNSError{Err: "no such host", Name: "generativelanguage.googleapis.com"}), true},
		{"connection reset", wrap(syscall.ECONNRESET), true},
		{"unexpected eof", wrap(io.ErrUnexpectedEOF), true},
		{"grpc resource exhausted text", errors.New("rpc error: code = ResourceExhausted desc = RESOURCE_EXHAUSTED"), true},
		{"s3 throttling 503", fmt.Errorf("error descargando face: %w", httpStatusError{503}), true},
		{"s3 missing object 404", fmt.Errorf("error descargando face: %w", httpStatusError{404}), false},
		{"model answered garbage", errors.New("no se encontró JSON en la respuesta de Gemini"), false},
		{"model json parse", fmt.Errorf("error parseando JSON: %w", errors.New("invalid character")), false},
		{"empty response", errors.New("respuesta vacía de gemini"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsTransientError(tc.err); got != tc.want {
				t.Fatalf("IsTransientError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
