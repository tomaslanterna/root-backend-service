package kyc

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"

	"google.golang.org/api/googleapi"
	"root-backend-service/internal/services/ai"
)

// IsTransientError dice si un error de AnalyzeIdentity es pasajero o del lado del servidor: cuota agotada de Gemini
// (429 / RESOURCE_EXHAUSTED), errores 5xx (de Gemini o de S3), timeouts, contexto vencido o cancelado, fallas de red,
// o Gemini sin configurar. En esos casos la verificación no se puede dar por rechazada: la persona tiene que poder
// volver a intentar.
//
// Lo que no entra acá (respuesta ilegible del modelo, foto inexistente en S3, 4xx de Gemini) se sigue tratando como
// hasta ahora.
func IsTransientError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || errors.Is(err, ai.ErrGeminiNotConfigured) {
		return true
	}
	// Gemini (REST): *apierror.APIError envuelve un *googleapi.Error con el código HTTP.
	var apiErr *googleapi.Error
	if errors.As(err, &apiErr) {
		return transientHTTPStatus(apiErr.Code)
	}
	// S3 (AWS SDK v2) y otros clientes HTTP exponen el código así.
	var httpErr interface{ HTTPStatusCode() int }
	if errors.As(err, &httpErr) && httpErr.HTTPStatusCode() > 0 {
		return transientHTTPStatus(httpErr.HTTPStatusCode())
	}
	// Red: *url.Error, *net.OpError, *net.DNSError y timeouts implementan net.Error.
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.EPIPE) {
		return true
	}
	// Errores gRPC o envueltos como texto.
	message := strings.ToUpper(err.Error())
	for _, marker := range []string{"RESOURCE_EXHAUSTED", "UNAVAILABLE", "DEADLINE_EXCEEDED"} {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}

func transientHTTPStatus(code int) bool {
	return code == http.StatusTooManyRequests || code == http.StatusRequestTimeout || code >= 500
}
