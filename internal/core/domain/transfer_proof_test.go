package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
		IsPurchaseProof: true, TicketeraMatches: true, EventMatches: true, TierName: "Tanda 2", TierMatches: true,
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
		{name: "varias entradas: cuenta el precio de una (RedTickets, 3 × UYU 1.600)", mutate: func(r *TransferProofReading, e *TransferProofExpectation) {
			e.TierName, e.FaceValue = "Campo VIP 1", 1600
			r.TierName, r.Quantity, r.UnitPrice = "Campo Vip 1 - Acceso hasta las 00:00hs - Preventa Santander", 3, 1600
		}},
		{name: "no es comprobante", mutate: func(r *TransferProofReading, _ *TransferProofExpectation) { r.IsPurchaseProof = false },
			code: PublishErrProofUnreadable},
		{name: "no es comprobante gana a otra ticketera", mutate: func(r *TransferProofReading, _ *TransferProofExpectation) {
			r.IsPurchaseProof, r.TicketeraMatches = false, false
		}, code: PublishErrProofUnreadable},
		{name: "otra ticketera", mutate: func(r *TransferProofReading, _ *TransferProofExpectation) { r.TicketeraMatches = false },
			code: PublishErrProofTicketeraMismatch, contains: []string{"elegí la ticketera donde compraste"}},
		{name: "otra ticketera gana a otro evento", mutate: func(r *TransferProofReading, _ *TransferProofExpectation) {
			r.TicketeraMatches, r.EventMatches = false, false
		}, code: PublishErrProofTicketeraMismatch},
		{name: "el total de varias no es el precio", mutate: func(r *TransferProofReading, _ *TransferProofExpectation) {
			r.Quantity, r.UnitPrice = 3, 4500
		}, code: PublishErrProofPriceMismatch},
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

func TestTransferProofVerified(t *testing.T) {
	key := func(s string) *string { return &s }
	cases := []struct {
		name string
		key  *string
		want *bool
	}{
		{"pdf", key("transfers/proofs/u/x.pdf"), boolPtr(true)},
		{"eml", key("transfers/proofs/u/x.eml"), boolPtr(true)},
		{"captura", key("transfers/proofs/u/x.jpg"), boolPtr(false)},
		{"png", key("transfers/proofs/u/x.png"), boolPtr(false)},
		{"sin comprobante", nil, nil},
		{"clave vacía", key(""), nil},
	}
	for _, tc := range cases {
		transfer := &Transfer{ID: "t1", ProofFileKey: tc.key}
		transfer.FillProofVerified()
		got := transfer.ProofVerified
		if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
			t.Fatalf("%s: proof_verified = %v, se esperaba %v", tc.name, got, tc.want)
		}
		raw, _ := json.Marshal(transfer)
		has := strings.Contains(string(raw), `"proof_verified"`)
		if has != (tc.want != nil) {
			t.Fatalf("%s: JSON %s", tc.name, raw)
		}
		if tc.want != nil && !*tc.want && !strings.Contains(string(raw), `"proof_verified":false`) {
			t.Fatalf("%s: una captura tiene que ir como false: %s", tc.name, raw)
		}
		if strings.Contains(string(raw), "transfers/proofs") {
			t.Fatalf("%s: la clave del comprobante no se muestra: %s", tc.name, raw)
		}
	}
}

func boolPtr(v bool) *bool { return &v }

func TestTransferScreenshotTicketeras(t *testing.T) {
	if got := TransferScreenshotTicketeras(""); len(got) != 1 || got[0] != "entraste" {
		t.Fatalf("por defecto = %q", got)
	}
	got := TransferScreenshotTicketeras(" Entraste , Otra,,")
	if len(got) != 2 || got[0] != "entraste" || got[1] != "otra" {
		t.Fatalf("lista = %q", got)
	}
	if !AcceptsScreenshotProof(got, " ENTRASTE ") || AcceptsScreenshotProof(got, "redtickets") || AcceptsScreenshotProof(got, "") {
		t.Fatal("AcceptsScreenshotProof")
	}
	if TicketeraDisplayName("redtickets") != "RedTickets" || TicketeraDisplayName("nueva") != "nueva" {
		t.Fatal("TicketeraDisplayName")
	}
}

func TestTransferProofFormatFromKey(t *testing.T) {
	for key, want := range map[string]string{
		"transfers/proofs/u/x.pdf":  TransferProofPDF,
		"transfers/proofs/u/x.eml":  TransferProofEML,
		"transfers/proofs/u/x.jpg":  TransferProofJPG,
		"transfers/proofs/u/x.webp": TransferProofWEBP,
		"transfers/proofs/u/x.gif":  "",
	} {
		if got := TransferProofFormatFromKey(key); got != want {
			t.Errorf("%s: %q, se esperaba %q", key, got, want)
		}
	}
}

func TestProofOrderKey(t *testing.T) {
	file := []byte("%PDF-1.7 comprobante")
	sum := sha256.Sum256(file)
	hash := "sha256:" + hex.EncodeToString(sum[:])
	cases := []struct {
		name, ticketera, order string
		want                   string
	}{
		{"orden de RedTickets", "redtickets", "ORD-86UGLEVB", "redtickets:ORD86UGLEVB"},
		{"minúsculas, espacios y #", " RedTickets ", " # ord 86ug-levb ", "redtickets:ORD86UGLEVB"},
		{"sin orden", "redtickets", "", hash},
		{"orden que es solo signos", "entraste", " - # ", hash},
	}
	for _, tc := range cases {
		if got := ProofOrderKey(tc.ticketera, tc.order, file); got != tc.want {
			t.Errorf("%s: %q, se esperaba %q", tc.name, got, tc.want)
		}
	}
	if ProofOrderKey("", "", []byte("otro archivo")) == hash {
		t.Fatal("archivos distintos tienen que dar claves distintas")
	}
}

func TestProofOrderSlotReleased(t *testing.T) {
	// Solo una cancelada (antes de pagarse) libera el lugar; todo lo demás ya usó la entrada o la tiene publicada.
	for status, released := range map[TransferStatus]bool{
		TransferStatusAvailable: false, TransferStatusNegotiating: false, TransferStatusReserved: false,
		TransferStatusPaymentPending: false, TransferStatusPaid: false, TransferStatusTicketSent: false,
		TransferStatusCompleted: false, TransferStatusDisputed: false, TransferStatusRefunded: false,
		TransferStatusChargeback: false, TransferStatusCancelled: true,
	} {
		if got := ProofOrderSlotReleased(status); got != released {
			t.Errorf("%s: libera = %v, se esperaba %v", status, got, released)
		}
	}
}

func TestCheckProofQuantity(t *testing.T) {
	own := func(status TransferStatus) ProofOrderUse { return ProofOrderUse{SellerID: "seller-1", Status: status} }
	other := func(status TransferStatus) ProofOrderUse { return ProofOrderUse{SellerID: "otra", Status: status} }
	cases := []struct {
		name     string
		uses     []ProofOrderUse
		quantity int
		message  string // "" = se puede publicar
	}{
		{name: "primera", quantity: 3},
		{name: "quedan", uses: []ProofOrderUse{own(TransferStatusAvailable), own(TransferStatusPaid)}, quantity: 3},
		{name: "la 4ª de 3", uses: []ProofOrderUse{own(TransferStatusAvailable), own(TransferStatusCompleted), own(TransferStatusRefunded)},
			quantity: 3, message: "Ya publicaste las 3 entradas de esa compra"},
		{name: "una sola", uses: []ProofOrderUse{own(TransferStatusAvailable)}, quantity: 1, message: "Ya publicaste la entrada de esa compra"},
		{name: "cantidad 0 cuenta como 1", uses: []ProofOrderUse{own(TransferStatusDisputed)}, quantity: 0, message: "Ya publicaste la entrada de esa compra"},
		{name: "otra cuenta", uses: []ProofOrderUse{other(TransferStatusAvailable)}, quantity: 1, message: "Las entradas de esa compra ya están publicadas"},
		{name: "mezcla", uses: []ProofOrderUse{own(TransferStatusAvailable), other(TransferStatusTicketSent)}, quantity: 2,
			message: "Las entradas de esa compra ya están publicadas"},
		{name: "la cancelada libera", uses: []ProofOrderUse{own(TransferStatusCancelled), other(TransferStatusCancelled)}, quantity: 1},
		{name: "cancelada de otra cuenta no cuenta para el mensaje", uses: []ProofOrderUse{own(TransferStatusAvailable), other(TransferStatusCancelled)},
			quantity: 1, message: "Ya publicaste la entrada de esa compra"},
	}
	for _, tc := range cases {
		err := CheckProofQuantity(tc.uses, "seller-1", tc.quantity)
		if tc.message == "" {
			if err != nil {
				t.Errorf("%s: err = %v", tc.name, err)
			}
			continue
		}
		if PublishErrorCode(err) != PublishErrProofQuantityUsed || err.Error() != tc.message {
			t.Errorf("%s: err = %v (código %q), se esperaba %q", tc.name, err, PublishErrorCode(err), tc.message)
		}
	}
	if ProofTierQuantity(-2) != 1 || ProofTierQuantity(0) != 1 || ProofTierQuantity(4) != 4 {
		t.Fatal("ProofTierQuantity")
	}
}
