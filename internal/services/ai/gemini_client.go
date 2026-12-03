package ai

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/google/generative-ai-go/genai"
	"google.golang.org/api/option"
)

// ErrGeminiNotConfigured: falta GEMINI_API_KEY. Es un problema del servidor, no de quien usa la app.
var ErrGeminiNotConfigured = errors.New("GEMINI_API_KEY no configurada")

var errGeminiClosed = errors.New("cliente gemini cerrado")

// GeminiClient comparte un único *genai.Client entre el moderador, el KYC y la búsqueda de entradas. Antes cada
// llamada creaba su propio cliente (cuatro clientes HTTP/gRPC nuevos por pedido) y lo cerraba al terminar.
//
// El SDK documenta que los métodos de genai.Client son seguros para uso concurrente y que el cliente se debe
// reutilizar. Cada llamada pide su propio *genai.GenerativeModel (Model), que es un struct liviano: así la
// configuración por llamada (temperatura, instrucciones de sistema) no se pisa entre pedidos simultáneos.
//
// El cliente se crea la primera vez que se usa (sync.Once). Crearlo no hace llamadas de red: un error ahí es de
// configuración y queda guardado (no se reintenta).
type GeminiClient struct {
	apiKey    string
	newClient func(ctx context.Context, apiKey string) (*genai.Client, error)

	once   sync.Once
	client *genai.Client
	err    error
}

// NewGeminiClient prepara el cliente compartido. Con apiKey vacía, Configured es false y Model devuelve
// ErrGeminiNotConfigured.
func NewGeminiClient(apiKey string) *GeminiClient {
	return &GeminiClient{apiKey: strings.TrimSpace(apiKey), newClient: newGenaiClient}
}

func newGenaiClient(ctx context.Context, apiKey string) (*genai.Client, error) {
	return genai.NewClient(ctx, option.WithAPIKey(apiKey))
}

// Configured dice si hay API key. Un *GeminiClient nil cuenta como no configurado.
func (g *GeminiClient) Configured() bool {
	return g != nil && g.apiKey != ""
}

// Model devuelve un modelo nuevo sobre el cliente compartido. Se puede configurar libremente: no se comparte.
func (g *GeminiClient) Model(name string) (*genai.GenerativeModel, error) {
	if !g.Configured() {
		return nil, ErrGeminiNotConfigured
	}
	g.once.Do(func() {
		// context.Background: el contexto de NewClient queda atado a los transportes del cliente, que vive
		// más que el pedido que lo creó.
		g.client, g.err = g.newClient(context.Background(), g.apiKey)
	})
	if g.err != nil {
		return nil, fmt.Errorf("creando cliente gemini: %w", g.err)
	}
	return g.client.GenerativeModel(name), nil
}

// Close cierra el cliente si llegó a crearse (si no, impide crearlo después). Se llama al apagar el servidor,
// cuando ya no hay pedidos en curso.
func (g *GeminiClient) Close() error {
	if g == nil {
		return nil
	}
	g.once.Do(func() { g.err = errGeminiClosed })
	if g.client == nil {
		return nil
	}
	return g.client.Close()
}
