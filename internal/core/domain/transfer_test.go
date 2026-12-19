package domain

import (
	"slices"
	"testing"
)

func TestTransferStatusChangeAllowed(t *testing.T) {
	cases := []struct {
		current  TransferStatus
		isSeller bool
		to       TransferStatus
		want     bool
	}{
		// Camino feliz: primero se paga, después se entrega.
		{TransferStatusPaid, true, TransferStatusTicketSent, true},
		{TransferStatusTicketSent, false, TransferStatusCompleted, true},
		{TransferStatusTicketSent, false, TransferStatusDisputed, true},
		// La entrada no se marca como enviada antes del pago (ni reservada ni con un pago en efectivo pendiente).
		{TransferStatusNegotiating, true, TransferStatusTicketSent, false},
		{TransferStatusReserved, true, TransferStatusTicketSent, false},
		{TransferStatusPaymentPending, true, TransferStatusTicketSent, false},
		// Cancelar antes de cobrar.
		{TransferStatusAvailable, true, TransferStatusCancelled, true},
		{TransferStatusNegotiating, true, TransferStatusCancelled, true},
		{TransferStatusNegotiating, false, TransferStatusCancelled, true},
		{TransferStatusReserved, true, TransferStatusCancelled, true},
		{TransferStatusReserved, false, TransferStatusCancelled, true},
		// Con un pago en curso o hecho ya no se cancela a mano (se reembolsa).
		{TransferStatusPaymentPending, false, TransferStatusCancelled, false},
		{TransferStatusPaid, true, TransferStatusCancelled, false},
		{TransferStatusPaid, false, TransferStatusCancelled, false},
		// Los estados del sistema nunca a mano.
		{TransferStatusNegotiating, false, TransferStatusPaid, false},
		{TransferStatusNegotiating, true, TransferStatusPaid, false},
		{TransferStatusReserved, false, TransferStatusPaymentPending, false},
		{TransferStatusTicketSent, false, TransferStatusRefunded, false},
		{TransferStatusDisputed, true, TransferStatusRefunded, false},
		{TransferStatusCompleted, false, TransferStatusChargeback, false},
		// El comprador no marca la entrada como enviada ni el vendedor cierra el trato.
		{TransferStatusPaid, false, TransferStatusTicketSent, false},
		{TransferStatusTicketSent, true, TransferStatusCompleted, false},
		// Un trato cerrado no se reabre.
		{TransferStatusCompleted, false, TransferStatusDisputed, false},
		{TransferStatusCompleted, true, TransferStatusTicketSent, false},
		{TransferStatusRefunded, false, TransferStatusDisputed, false},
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

func TestPayableTransferStatuses(t *testing.T) {
	for _, status := range []TransferStatus{TransferStatusNegotiating, TransferStatusReserved, TransferStatusPaymentPending} {
		if !slices.Contains(PayableTransferStatuses, status) {
			t.Errorf("%s debería aceptar un pago aprobado", status)
		}
	}
	for _, status := range []TransferStatus{
		TransferStatusAvailable, TransferStatusPaid, TransferStatusTicketSent, TransferStatusCompleted,
		TransferStatusDisputed, TransferStatusRefunded, TransferStatusChargeback, TransferStatusCancelled,
	} {
		if slices.Contains(PayableTransferStatuses, status) {
			t.Errorf("%s no debería aceptar un pago", status)
		}
	}
}

func TestTransferIsClosed(t *testing.T) {
	closed := []TransferStatus{TransferStatusCompleted, TransferStatusRefunded, TransferStatusChargeback, TransferStatusCancelled}
	open := []TransferStatus{
		TransferStatusAvailable, TransferStatusNegotiating, TransferStatusReserved, TransferStatusPaymentPending,
		TransferStatusPaid, TransferStatusTicketSent, TransferStatusDisputed,
	}
	for _, status := range closed {
		if !TransferIsClosed(status) {
			t.Errorf("%s debería estar cerrada", status)
		}
	}
	for _, status := range open {
		if TransferIsClosed(status) {
			t.Errorf("%s no debería estar cerrada", status)
		}
	}
}
