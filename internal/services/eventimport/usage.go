package eventimport

import (
	"fmt"
	"sync"

	"google.golang.org/genai"
)

// Prices of gemini-2.5-flash in the Gemini API (December 2026), in US dollars.
// Thinking is billed as output. Searches with Google are free up to
// FreeGroundedPerDay a day (shared by every run of the day) and then cost
// GroundedPrice each.
const (
	InputPricePerMillion  = 0.30
	OutputPricePerMillion = 2.50
	GroundedPrice         = 0.035
	FreeGroundedPerDay    = 1500
)

// GeminiUsage adds up what one run asks of Gemini, so each run says what it
// cost. It is safe for concurrent use; a nil *GeminiUsage records nothing.
type GeminiUsage struct {
	mu sync.Mutex
	// Calls are the answers Gemini gave; Grounded, those that searched Google.
	Calls, Grounded int
	// Input counts the prompt and what the search added; Output, the answer;
	// Thinking, the part of the output spent thinking.
	Input, Output, Thinking int64
	// Estimated are calls made by code that doesn't report tokens (the ticket
	// reader), with their input estimated from the text sent.
	Estimated      int
	EstimatedInput int64
}

func (u *GeminiUsage) record(resp *genai.GenerateContentResponse, grounded bool) {
	if u == nil || resp == nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.Calls++
	if grounded {
		u.Grounded++
	}
	if m := resp.UsageMetadata; m != nil {
		u.Input += int64(m.PromptTokenCount) + int64(m.ToolUsePromptTokenCount)
		u.Output += int64(m.CandidatesTokenCount) + int64(m.ThoughtsTokenCount)
		u.Thinking += int64(m.ThoughtsTokenCount)
	}
}

// AddEstimated records a call whose tokens aren't reported, from the length of
// the text sent (about 4 characters a token).
func (u *GeminiUsage) AddEstimated(promptChars int) {
	if u == nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.Estimated++
	u.EstimatedInput += int64(promptChars / 4)
}

// TokenCost is what the tokens cost, in US dollars. The output of the
// estimated calls isn't known: it is a short JSON, left out.
func (u *GeminiUsage) TokenCost() float64 {
	if u == nil {
		return 0
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return float64(u.Input+u.EstimatedInput)*InputPricePerMillion/1e6 + float64(u.Output)*OutputPricePerMillion/1e6
}

// Summary is the line the run ends with.
func (u *GeminiUsage) Summary() string {
	if u == nil {
		return "Gemini: sin uso"
	}
	cost := u.TokenCost()
	u.mu.Lock()
	defer u.mu.Unlock()
	return fmt.Sprintf("Gemini: %d llamadas (%d con búsqueda en Google) + %d de lectura de entradas · %s tokens de entrada, %s de salida (%s pensando) · tokens ≈ US$ %.2f · búsquedas: gratis hasta %d por día; si se cobraran, US$ %.2f más",
		u.Calls, u.Grounded, u.Estimated, compact(u.Input+u.EstimatedInput), compact(u.Output), compact(u.Thinking), cost,
		FreeGroundedPerDay, float64(u.Grounded)*GroundedPrice)
}

func compact(n int64) string {
	switch {
	case n >= 1e6:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1e3:
		return fmt.Sprintf("%.0fk", float64(n)/1e3)
	}
	return fmt.Sprint(n)
}

func grounded(cfg *genai.GenerateContentConfig) bool {
	if cfg == nil {
		return false
	}
	for _, t := range cfg.Tools {
		if t != nil && t.GoogleSearch != nil {
			return true
		}
	}
	return false
}
