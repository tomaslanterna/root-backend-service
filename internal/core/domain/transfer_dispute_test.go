package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestIsTransferDisputeEvidenceKey(t *testing.T) {
	prefix := TransferDisputeEvidencePrefix("t1")
	for key, want := range map[string]bool{
		prefix + "0b7f2c0e-6d1f-4c4a-9d5e-2f1d7c3a9b10.pdf":                              true,
		prefix + "0b7f2c0e-6d1f-4c4a-9d5e-2f1d7c3a9b10.png":                              true,
		TransferDisputeEvidencePrefix("t2") + "0b7f2c0e-6d1f-4c4a-9d5e-2f1d7c3a9b10.pdf": false,
		prefix + "../t2/0b7f2c0e-6d1f-4c4a-9d5e-2f1d7c3a9b10.pdf":                        false,
		"https://evil.example.com/x.pdf":                                                 false,
	} {
		if got := IsTransferDisputeEvidenceKey("t1", key); got != want {
			t.Errorf("%s: %v", key, got)
		}
	}
}

func TestCleanDisputeText(t *testing.T) {
	if got, err := CleanDisputeText("  Hola, no anda  ", 5, 20); err != nil || got != "Hola, no anda" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := CleanDisputeText("ñandú", 6, 20); !errors.Is(err, ErrDisputeInvalidText) {
		t.Fatalf("corto (cuenta letras, no bytes): %v", err)
	}
	if _, err := CleanDisputeText(strings.Repeat("á", 21), 1, 20); !errors.Is(err, ErrDisputeInvalidText) {
		t.Fatalf("largo: %v", err)
	}
}

func TestDisputeChecks(t *testing.T) {
	now := time.Date(2026, 12, 18, 20, 0, 0, 0, time.UTC)
	buyer := "buyer"
	later, earlier := now.Add(time.Hour), now.Add(-time.Hour)
	tr := &Transfer{SellerID: "seller", BuyerID: &buyer, Status: TransferStatusTicketSent, AutoCompleteAt: &later}
	if err := CheckDisputeOpening(tr, "buyer", now); err != nil {
		t.Fatal(err)
	}
	if err := CheckDisputeOpening(tr, "seller", now); !errors.Is(err, ErrTransferForbidden) {
		t.Fatal(err)
	}
	tr.AutoCompleteAt = &earlier
	if err := CheckDisputeOpening(tr, "buyer", now); !errors.Is(err, ErrDisputeWindowClosed) {
		t.Fatal(err)
	}

	d := &TransferDispute{SellerReplyDueAt: &later}
	if err := CheckDisputeReply(tr, d, "seller", now); err != nil {
		t.Fatal(err)
	}
	if err := CheckDisputeReply(tr, d, "buyer", now); !errors.Is(err, ErrTransferForbidden) {
		t.Fatal(err)
	}
	if err := CheckDisputeReply(tr, d, "seller", later); !errors.Is(err, ErrDisputeReplyClosed) {
		t.Fatal(err)
	}
	reply := "listo"
	d.SellerReply = &reply
	if err := CheckDisputeReply(tr, d, "seller", now); !errors.Is(err, ErrDisputeAlreadyReplied) {
		t.Fatal(err)
	}
	d.ResolvedAt = &now
	if err := CheckDisputeReply(tr, d, "seller", now); !errors.Is(err, ErrDisputeAlreadyResolved) {
		t.Fatal(err)
	}
	if !ValidDisputeResolution("refund") || !ValidDisputeResolution("release") || ValidDisputeResolution("REFUND") {
		t.Fatal("resoluciones")
	}
}
