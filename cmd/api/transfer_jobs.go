package main

import (
	"context"
	"log"
	"time"

	"root-backend-service/internal/core/ports"
	coreServices "root-backend-service/internal/core/services"
)

// runTransferJobs corre los trabajos programados de transferencias (B9) hasta que ctx termina:
//
//	cada 1 min    reservas vencidas → a la venta
//	cada 5 min    no entregó a tiempo → reembolso; le quedan menos de 3 h → recordatorio
//	cada 15 min   entrada enviada sin queja pasado el plazo → completada
//	cada hora     tokens de Mercado Pago que vencen pronto → renovar; notificaciones de pago pendientes → reintentar
//	una por día   conciliación con Mercado Pago (al arrancar y cuando cambia el día de Montevideo)
//
// Cada trabajo es idempotente; un pánico en uno no frena a los demás.
func runTransferJobs(ctx context.Context, transfers ports.TransferService, accounts ports.PaymentAccountService) {
	run := func(name string, fn func() (int, error)) {
		safely("transfers "+name, func() {
			n, err := fn()
			if err != nil && ctx.Err() == nil {
				log.Printf("transfers %s: %v", name, err)
			}
			if n > 0 {
				log.Printf("transfers %s: %d", name, n)
			}
		})
	}
	releaseExpired := func() {
		run("release expired reservations", func() (int, error) { return transfers.ReleaseExpiredReservations(ctx) })
	}
	refundOverdue := func() {
		run("refund overdue deliveries", func() (int, error) { return transfers.RefundOverdueDeliveries(ctx) })
		run("remind pending deliveries", func() (int, error) { return transfers.RemindPendingDeliveries(ctx) })
	}
	completeDue := func() {
		run("complete due transfers", func() (int, error) { return transfers.CompleteDueTransfers(ctx) })
	}
	hourly := func() {
		run("retry payment events", func() (int, error) { return transfers.RetryPaymentEvents(ctx) })
		run("renew payment tokens", func() (int, error) {
			refreshed, expired, err := accounts.RefreshExpiringTokens(ctx)
			if expired > 0 {
				log.Printf("transfers renew payment tokens: %d accounts need to reconnect", expired)
			}
			return refreshed, err
		})
	}
	var reconciledFor time.Time
	reconcile := func() {
		today := coreServices.MontevideoDate(time.Now())
		if today.Equal(reconciledFor) {
			return
		}
		ok := true
		run("reconcile payments", func() (int, error) {
			n, err := transfers.ReconcilePayments(ctx)
			ok = err == nil
			return n, err
		})
		if ok {
			reconciledFor = today
		}
	}

	// Al arrancar: lo que haya quedado pendiente mientras el servidor estaba caído.
	releaseExpired()
	refundOverdue()
	completeDue()
	hourly()
	reconcile()

	minute := time.NewTicker(time.Minute)
	defer minute.Stop()
	fiveMinutes := time.NewTicker(5 * time.Minute)
	defer fiveMinutes.Stop()
	quarter := time.NewTicker(15 * time.Minute)
	defer quarter.Stop()
	hour := time.NewTicker(time.Hour)
	defer hour.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-minute.C:
			releaseExpired()
		case <-fiveMinutes.C:
			refundOverdue()
		case <-quarter.C:
			completeDue()
		case <-hour.C:
			hourly()
			reconcile()
		}
	}
}
