package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func proofExpectation() TransferProofExpectation {
	return TransferProofExpectation{
		EventTitle: "Fiesta de prueba",
		EventDate:  time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC),
		TierName:   "General - Tanda 2",
		FaceValue:  1500,
		Currency:   TransferCurrencyUYU,
	}
}

func okReading() TransferProofReading {
	return TransferProofReading{
		IsPurchaseProof: true, EventMatches: true, TierName: "Tanda 2", TierMatches: true,
		UnitPrice: 1500, Currency: "UYU", Quantity: 1, OrderID: "A-1",
	}
}

func TestCheckProofReading(t *testing.T) {
	cases := []struct {
		name     string
		mutate   func(*TransferProofReading, *TransferProofExpectation)
		code     string
		contains []string
	}{
		{name: "coincide", mutate: func(*TransferProofReading, *TransferProofExpectation) {}},
		{name: "moneda escrita como $U", mutate: func(r *TransferProofReading, _ *TransferProofExpectation) { r.Currency = "$U" }},
		{name: "dentro de 1 unidad", mutate: func(r *TransferProofReading, e *TransferProofExpectation) {
			e.FaceValue, r.UnitPrice = 50, 50.9
		}},
		{name: "dentro del 1 %", mutate: func(r *TransferProofReading, _ *TransferProofExpectation) { r.UnitPrice = 1514 }},
		{name: "en dólares", mutate: func(r *TransferProofReading, e *TransferProofExpectation) {
			e.FaceValue, e.Currency, r.UnitPrice, r.Currency = 40, TransferCurrencyUSD, 40, "U$S"
		}},
		{name: "no es comprobante", mutate: func(r *TransferProofReading, _ *TransferProofExpectation) { r.IsPurchaseProof = false },
			code: PublishErrProofUnreadable},
		{name: "otro evento", mutate: func(r *TransferProofReading, _ *TransferProofExpectation) { r.EventMatches = false },
			code: PublishErrProofEventMismatch, contains: []string{"Fiesta de prueba"}},
		{name: "otra tanda", mutate: func(r *TransferProofReading, _ *TransferProofExpectation) { r.TierMatches = false },
			code: PublishErrProofTierMismatch},
		{name: "más del 1 %", mutate: func(r *TransferProofReading, _ *TransferProofExpectation) { r.UnitPrice = 1516 },
			code: PublishErrProofPriceMismatch, contains: []string{"$U 1.516", "$U 1.500"}},
		{name: "más barata", mutate: func(r *TransferProofReading, _ *TransferProofExpectation) { r.UnitPrice = 1200 },
			code: PublishErrProofPriceMismatch, contains: []string{"$U 1.200"}},
		{name: "más de 1 unidad en precio chico", mutate: func(r *TransferProofReading, e *TransferProofExpectation) {
			e.FaceValue, r.UnitPrice = 50, 51.5
		}, code: PublishErrProofPriceMismatch},
		{name: "otra moneda", mutate: func(r *TransferProofReading, _ *TransferProofExpectation) { r.Currency = "USD" },
			code: PublishErrProofPriceMismatch, contains: []string{"US$ 1.500"}},
		{name: "moneda desconocida", mutate: func(r *TransferProofReading, _ *TransferProofExpectation) { r.Currency = "ARS" },
			code: PublishErrProofPriceMismatch, contains: []string{"ARS 1.500"}},
		{name: "sin precio", mutate: func(r *TransferProofReading, _ *TransferProofExpectation) { r.UnitPrice = 0 },
			code: PublishErrProofPriceMismatch, contains: []string{"no pudimos leer"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reading, expected := okReading(), proofExpectation()
			tc.mutate(&reading, &expected)
			err := CheckProofReading(reading, expected)
			if got := PublishErrorCode(err); got != tc.code {
				t.Fatalf("código = %q, se esperaba %q (err %v)", got, tc.code, err)
			}
			if tc.code != "" && !errors.Is(err, ErrTransferInvalidInput) {
				t.Fatalf("el rechazo tiene que ser un TransferPublishError: %v", err)
			}
			for _, want := range tc.contains {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("el mensaje %q no dice %q", err.Error(), want)
				}
			}
		})
	}
}

func TestFormatMoney(t *testing.T) {
	cases := map[string]struct {
		amount   float64
		currency string
	}{
		"$U 1.500":      {1500, TransferCurrencyUYU},
		"US$ 45,50":     {45.5, TransferCurrencyUSD},
		"$U 1.234.567":  {1234567, TransferCurrencyUYU},
		"$U 999":        {999, TransferCurrencyUYU},
		"$ 10":          {10, ""},
		"ARS 12.000,05": {12000.05, "ARS"},
	}
	for want, tc := range cases {
		if got := FormatMoney(tc.amount, tc.currency); got != want {
			t.Errorf("FormatMoney(%v, %q) = %q, se esperaba %q", tc.amount, tc.currency, got, want)
		}
	}
}

func TestTransferProofFormatFromKey(t *testing.T) {
	for key, want := range map[string]string{
		"transfers/proofs/u/x.pdf": TransferProofPDF,
		"transfers/proofs/u/x.eml": TransferProofEML,
		"transfers/proofs/u/x.jpg": "",
	} {
		if got := TransferProofFormatFromKey(key); got != want {
			t.Errorf("%s: %q, se esperaba %q", key, got, want)
		}
	}
}
