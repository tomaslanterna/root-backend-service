package services

import (
	"log"

	"root-backend-service/internal/core/domain"
)

// logUnappliedPayment deja registro de un pago aprobado que no movió la transferencia a PAID. Si ya estaba
// PAID es un reintento normal de MercadoPago; en otro estado (COMPLETED, CANCELLED…) puede ser un pago doble
// que hay que revisar a mano para devolverlo.
func logUnappliedPayment(paymentID string, transfer *domain.Transfer) {
	if transfer.Status == domain.TransferStatusPaid {
		return
	}
	log.Printf("mercadopago: approved payment %s for transfer %s in status %s was not applied", paymentID, transfer.ID, transfer.Status)
}
