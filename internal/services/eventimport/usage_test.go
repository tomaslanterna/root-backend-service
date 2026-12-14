package eventimport

import (
	"math"
	"strings"
	"testing"

	"google.golang.org/genai"
)

func TestGeminiUsage(t *testing.T) {
	u := &GeminiUsage{}
	search := &genai.GenerateContentConfig{Tools: []*genai.Tool{{GoogleSearch: &genai.GoogleSearch{}}}}
	u.record(&genai.GenerateContentResponse{UsageMetadata: &genai.GenerateContentResponseUsageMetadata{
		PromptTokenCount: 600_000, ToolUsePromptTokenCount: 400_000, CandidatesTokenCount: 200_000, ThoughtsTokenCount: 800_000,
	}}, grounded(search))
	u.record(&genai.GenerateContentResponse{}, grounded(&genai.GenerateContentConfig{}))
	u.AddEstimated(4_000_000) // ~1M tokens

	if u.Calls != 2 || u.Grounded != 1 || u.Input != 1_000_000 || u.Output != 1_000_000 || u.Thinking != 800_000 || u.EstimatedInput != 1_000_000 {
		t.Fatalf("%+v", u)
	}
	// 2M input × 0.30 + 1M output × 2.50
	if got := u.TokenCost(); math.Abs(got-3.10) > 1e-9 {
		t.Fatalf("costo %v", got)
	}
	s := u.Summary()
	for _, want := range []string{"2 llamadas (1 con búsqueda en Google) + 1 de lectura de entradas", "2.0M tokens de entrada", "1.0M de salida (800k pensando)", "US$ 3.10", "US$ 0.04 más"} {
		if !strings.Contains(s, want) {
			t.Errorf("falta %q en %q", want, s)
		}
	}

	var none *GeminiUsage
	none.record(&genai.GenerateContentResponse{}, true)
	none.AddEstimated(10)
	if none.TokenCost() != 0 || none.Summary() != "Gemini: sin uso" {
		t.Fatal("un uso nil no tiene que fallar")
	}
}
