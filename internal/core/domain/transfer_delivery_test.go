package domain

import (
	"errors"
	"testing"
	"time"
)

func TestTransferAutoCompleteAt(t *testing.T) {
	sent := time.Date(2026, 12, 18, 22, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { v := sent.Add(d); return &v }
	cases := []struct {
		name       string
		start, end *time.Time
		want       time.Time
	}{
		{"sin evento: 24 h", nil, nil, sent.Add(24 * time.Hour)},
		{"con fin: 24 h después del fin", at(48 * time.Hour), at(54 * time.Hour), sent.Add(78 * time.Hour)},
		{"sin fin: inicio + 7 h + 24 h", at(48 * time.Hour), nil, sent.Add(48*time.Hour + EventDefaultDuration + 24*time.Hour)},
		{"evento ya terminado: 24 h desde la entrega", at(-48 * time.Hour), at(-40 * time.Hour), sent.Add(24 * time.Hour)},
	}
	for _, tc := range cases {
		if got := TransferAutoCompleteAt(sent, tc.start, tc.end); !got.Equal(tc.want) {
			t.Fatalf("%s: %v, se esperaba %v", tc.name, got, tc.want)
		}
	}
}

func TestIsTransferTicketKey(t *testing.T) {
	ok := TransferTicketPrefix("t1") + "0f8fad5b-d9cb-469f-a165-70867728950e.pdf"
	if !IsTransferTicketKey("t1", ok) {
		t.Fatal("clave válida")
	}
	for _, bad := range []string{
		"https://example.com/entrada.pdf",
		TransferTicketPrefix("t2") + "0f8fad5b-d9cb-469f-a165-70867728950e.pdf",
		TransferTicketPrefix("t1") + "../otra/0f8fad5b-d9cb-469f-a165-70867728950e.pdf",
		TransferTicketPrefix("t1") + "0f8fad5b-d9cb-469f-a165-70867728950e.exe",
	} {
		if IsTransferTicketKey("t1", bad) {
			t.Fatalf("no es una clave de esta entrada: %q", bad)
		}
	}
}

func TestCheckDelivery(t *testing.T) {
	file, nominal := DeliveryMethodFile, DeliveryMethodNominal
	paid := func(method *string) *Transfer {
		t := payableTransfer(TransferStatusPaid)
		t.DeliveryMethod = method
		return t
	}
	cases := []struct {
		name    string
		t       *Transfer
		seller  string
		hasFile bool
		want    error
	}{
		{"archivo con archivo", paid(&file), "seller", true, nil},
		{"archivo sin archivo", paid(&file), "seller", false, ErrTicketRequired},
		{"nominal sin archivo", paid(&nominal), "seller", false, nil},
		{"vieja sin forma de entrega", paid(nil), "seller", false, nil},
		{"otro usuario", paid(&file), "buyer", true, ErrTransferForbidden},
		{"no está paga", payableTransfer(TransferStatusReserved), "seller", true, ErrTransferInvalidTransition},
	}
	for _, tc := range cases {
		if err := CheckDelivery(tc.t, tc.seller, tc.hasFile); !errors.Is(err, tc.want) {
			t.Fatalf("%s: %v, se esperaba %v", tc.name, err, tc.want)
		}
	}
}
