package transferproof

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/services/ai"
)

func TestVerifierChecksAuthenticityBeforeReading(t *testing.T) {
	checker := NewChecker(Config{LookupTXT: fakeDNS(t, "tickets.example.uy")})
	expected := domain.TransferProofExpectation{EventTitle: "Fiesta", TierName: "General", FaceValue: 1500, Currency: "UYU"}
	cases := []struct {
		name string
		doc  domain.TransferProofDocument
		code string
		err  error
	}{
		{name: "PDF editado (subido antes de estas reglas)", doc: domain.TransferProofDocument{Format: domain.TransferProofPDF,
			Data: buildPDF(pdfOptions{info: "/Producer (iLovePDF)"})}, code: domain.PublishErrProofNotOriginal},
		{name: "foto guardada como pdf", doc: domain.TransferProofDocument{Format: domain.TransferProofPDF, Data: []byte("\xff\xd8\xff\xe0 jpeg")},
			code: domain.PublishErrProofNotOriginal},
		{name: "el contenido no coincide con la extensión", doc: domain.TransferProofDocument{Format: domain.TransferProofEML,
			Data: buildPDF(pdfOptions{})}, code: domain.PublishErrProofNotOriginal},
		{name: "mail original pero sin Gemini", doc: domain.TransferProofDocument{Format: domain.TransferProofEML,
			Data: signMail(t, rawMail("ventas@tickets.example.uy", mailBody), "tickets.example.uy")}, err: ai.ErrGeminiNotConfigured},
		{name: "PDF original pero sin Gemini", doc: domain.TransferProofDocument{Format: domain.TransferProofPDF, Data: buildPDF(pdfOptions{})},
			err: ai.ErrGeminiNotConfigured},
		{name: "captura sin chequeo de autenticidad, se lee igual", doc: domain.TransferProofDocument{Format: domain.TransferProofJPG,
			Data: sampleImages(t).jpg}, err: ai.ErrGeminiNotConfigured},
		{name: "captura que no es la imagen que dice la clave", doc: domain.TransferProofDocument{Format: domain.TransferProofJPG,
			Data: sampleImages(t).png}, code: domain.PublishErrProofNotOriginal},
		{name: "PDF guardado como captura", doc: domain.TransferProofDocument{Format: domain.TransferProofPNG,
			Data: buildPDF(pdfOptions{})}, code: domain.PublishErrProofNotOriginal},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewVerifier(checker, ai.NewGeminiClient("")).ReadProof(context.Background(), tc.doc, expected)
			if got := domain.PublishErrorCode(err); got != tc.code {
				t.Fatalf("código = %q, se esperaba %q (err %v)", got, tc.code, err)
			}
			if tc.err != nil && !errors.Is(err, tc.err) {
				t.Fatalf("err = %v, se esperaba %v", err, tc.err)
			}
		})
	}
}

func TestDecodeProofReading(t *testing.T) {
	reading, err := decodeProofReading("```json\n{\"is_purchase_proof\":true,\"ticketera_matches\":true,\"event_matches\":true,\"tier_name\":\"Tanda 2\",\"tier_matches\":true," +
		"\"unit_price\":1500.5,\"currency\":\"UYU\",\"quantity\":2,\"order_id\":\"A-9\"}\n```")
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := domain.TransferProofReading{IsPurchaseProof: true, TicketeraMatches: true, EventMatches: true, TierName: "Tanda 2", TierMatches: true,
		UnitPrice: 1500.5, Currency: "UYU", Quantity: 2, OrderID: "A-9"}
	if *reading != want {
		t.Fatalf("lectura = %+v", *reading)
	}
	for _, bad := range []string{"", "sin json", "{roto"} {
		if _, err := decodeProofReading(bad); err == nil {
			t.Errorf("%q tenía que fallar", bad)
		}
	}
}

func TestProofPromptHasExpectedData(t *testing.T) {
	prompt := proofPrompt(domain.TransferProofExpectation{
		EventTitle: "Fiesta de fin de año", EventDate: time.Date(2027, 1, 1, 2, 0, 0, 0, time.UTC),
		TierName: "General - Tanda 2", FaceValue: 1500, Currency: "UYU", Ticketera: "redtickets",
	})
	for _, want := range []string{`"Fiesta de fin de año"`, "2026-12-31 23:00", `"General - Tanda 2"`, "UYU", "SIN cargos de servicio",
		`"RedTickets"`, "ticketera_matches: false SOLO", "3 × UYU 1.600,00", "unit_price 1600", "por el SENTIDO",
		`"Campo Vip 1 - Acceso hasta las 00:00hs - Preventa Santander" coincide con "Campo VIP 1"`,
		"DE LA TANDA ELEGIDA", "2 General + 1 VIP y la tanda VIP, quantity es 1", "nunca menos de 1"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("el prompt no dice %q", want)
		}
	}
	schema := proofSchema()
	if len(schema.Required) != 9 || schema.Properties["unit_price"] == nil || schema.Properties["ticketera_matches"] == nil {
		t.Fatalf("schema = %+v", schema)
	}
}
