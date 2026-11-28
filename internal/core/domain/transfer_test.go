package domain

import "testing"

func TestTransferStatusChangeAllowed(t *testing.T) {
	cases := []struct {
		current  TransferStatus
		isSeller bool
		to       TransferStatus
		want     bool
	}{
		// Lo que hace la app hoy.
		{TransferStatusNegotiating, true, TransferStatusTicketSent, true},
		{TransferStatusPaid, true, TransferStatusTicketSent, true},
		{TransferStatusTicketSent, false, TransferStatusCompleted, true},
		{TransferStatusTicketSent, false, TransferStatusDisputed, true},
		// Cancelar antes de cobrar.
		{TransferStatusAvailable, true, TransferStatusCancelled, true},
		{TransferStatusNegotiating, true, TransferStatusCancelled, true},
		{TransferStatusNegotiating, false, TransferStatusCancelled, true},
		// PAID nunca a mano.
		{TransferStatusNegotiating, false, TransferStatusPaid, false},
		{TransferStatusNegotiating, true, TransferStatusPaid, false},
		// El comprador no marca la entrada como enviada ni el vendedor cierra el trato.
		{TransferStatusNegotiating, false, TransferStatusTicketSent, false},
		{TransferStatusTicketSent, true, TransferStatusCompleted, false},
		{TransferStatusPaid, true, TransferStatusCancelled, false},
		{TransferStatusPaid, false, TransferStatusCancelled, false},
		// Un trato cerrado no se reabre.
		{TransferStatusCompleted, false, TransferStatusDisputed, false},
		{TransferStatusCompleted, true, TransferStatusTicketSent, false},
		{TransferStatusCancelled, true, TransferStatusAvailable, false},
		{TransferStatusNegotiating, true, TransferStatusAvailable, false},
		// Valores inventados.
		{TransferStatusNegotiating, true, TransferStatus("WHATEVER"), false},
	}
	for _, c := range cases {
		if got := TransferStatusChangeAllowed(c.current, c.isSeller, c.to); got != c.want {
			t.Errorf("%s -> %s (seller=%v): got %v, want %v", c.current, c.to, c.isSeller, got, c.want)
		}
	}
}
