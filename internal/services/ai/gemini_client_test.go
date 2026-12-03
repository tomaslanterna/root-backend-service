package ai

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/generative-ai-go/genai"
)

func TestGeminiClientWithoutAPIKeyIsNotConfigured(t *testing.T) {
	for name, client := range map[string]*GeminiClient{"empty": NewGeminiClient("  "), "nil": nil} {
		if client.Configured() {
			t.Fatalf("%s: client without key reported as configured", name)
		}
		if _, err := client.Model("gemini-2.5-flash"); !errors.Is(err, ErrGeminiNotConfigured) {
			t.Fatalf("%s: expected ErrGeminiNotConfigured, got %v", name, err)
		}
		if err := client.Close(); err != nil {
			t.Fatalf("%s: closing an unused client: %v", name, err)
		}
	}
}

// Un solo cliente para todos los pedidos, aunque lleguen juntos: antes se creaba uno por llamada.
func TestGeminiClientIsCreatedOnceAndShared(t *testing.T) {
	var created atomic.Int32
	client := NewGeminiClient("test-key")
	client.newClient = func(context.Context, string) (*genai.Client, error) {
		created.Add(1)
		return new(genai.Client), nil
	}

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			model, err := client.Model("gemini-2.5-flash")
			if err != nil || model == nil {
				t.Errorf("model: %v", err)
			}
		}()
	}
	wg.Wait()
	if got := created.Load(); got != 1 {
		t.Fatalf("expected one shared client, created %d", got)
	}

	// Cada llamada recibe su propio modelo: configurarlo no afecta a las demás.
	first, _ := client.Model("gemini-2.5-flash")
	second, _ := client.Model("gemini-2.5-flash")
	first.SetTemperature(0)
	if first == second || second.Temperature != nil {
		t.Fatal("models must not be shared between calls")
	}
}

func TestGeminiClientKeepsCreationError(t *testing.T) {
	var created atomic.Int32
	client := NewGeminiClient("test-key")
	client.newClient = func(context.Context, string) (*genai.Client, error) {
		created.Add(1)
		return nil, errors.New("bad options")
	}
	for i := 0; i < 3; i++ {
		if _, err := client.Model("gemini-2.5-flash"); err == nil {
			t.Fatal("expected the creation error")
		}
	}
	if created.Load() != 1 {
		t.Fatalf("a configuration error must not be retried on every call: %d", created.Load())
	}
}

func TestGeminiClientClosedBeforeUseRefusesModels(t *testing.T) {
	client := NewGeminiClient("test-key")
	client.newClient = func(context.Context, string) (*genai.Client, error) {
		t.Fatal("a closed client must not be created")
		return nil, nil
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Model("gemini-2.5-flash"); err == nil {
		t.Fatal("expected an error after Close")
	}
}
