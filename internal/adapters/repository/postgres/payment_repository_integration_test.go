package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"root-backend-service/internal/core/domain"
)

// Notificaciones del webhook, pagos, reembolsos y los cambios de estado por pago (B7). Opt-in, en un esquema aleatorio
// (ver openPaymentsTestSchema):
//
//	PAYMENTS_TEST_DATABASE_URL=postgres://... go test ./internal/adapters/repository/postgres -run TestPaymentRepositoryPostgres -v
func TestPaymentRepositoryPostgresIntegration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db := openPaymentsTestSchema(t, ctx)
	repo := NewPaymentRepository(db)
	transfers := NewTransferRepository(db)
	accounts := NewPaymentAccountRepository(db)

	// Notificaciones: una fila por pago y acción; repetirla la vuelve a dejar pendiente.
	n := domain.PaymentNotification{Provider: "mercadopago", Topic: "payment", ResourceID: "987", Action: "payment.updated",
		ProviderUserID: "555", RequestID: "req-1"}
	first, err := repo.SaveWebhookEvent(ctx, n)
	if err != nil || first.ID == 0 || first.ProviderUserID != "555" || first.ProcessedAt != nil {
		t.Fatalf("guardar: %+v %v", first, err)
	}
	if err := repo.FinishWebhookEvent(ctx, first.ID, first.ReceivedAt, "", false); err != nil {
		t.Fatal(err)
	}
	done, err := repo.GetWebhookEvent(ctx, first.ID)
	if err != nil || done.ProcessedAt == nil || done.Attempts != 1 || done.LastError != nil {
		t.Fatalf("procesada: %+v %v", done, err)
	}
	n.RequestID = ""
	again, err := repo.SaveWebhookEvent(ctx, n)
	if err != nil || again.ID != first.ID || again.ProcessedAt != nil || again.Attempts != 0 || !again.ReceivedAt.After(first.ReceivedAt) ||
		again.RequestID != "req-1" {
		t.Fatalf("repetida: %+v %v", again, err)
	}
	// Si llegó otra mientras se procesaba (received_at cambió), terminar la vieja no la cierra.
	if err := repo.FinishWebhookEvent(ctx, again.ID, first.ReceivedAt, "", false); err != nil {
		t.Fatal(err)
	}
	if still, _ := repo.GetWebhookEvent(ctx, again.ID); still.ProcessedAt != nil {
		t.Fatal("una notificación más nueva sigue pendiente")
	}
	if err := repo.FinishWebhookEvent(ctx, again.ID, again.ReceivedAt, "mercado pago caído", true); err != nil {
		t.Fatal(err)
	}
	retry, _ := repo.GetWebhookEvent(ctx, again.ID)
	if retry.ProcessedAt != nil || retry.Attempts != 1 || retry.LastError == nil || *retry.LastError != "mercado pago caído" {
		t.Fatalf("para reintentar: %+v", retry)
	}
	other, err := repo.SaveWebhookEvent(ctx, domain.PaymentNotification{Provider: "mercadopago", Topic: "payment", ResourceID: "988", Action: "payment.created"})
	if err != nil || other.ProviderUserID != "" {
		t.Fatalf("sin user_id: %+v %v", other, err)
	}
	pending, err := repo.PendingWebhookEvents(ctx, time.Now().Add(time.Minute), 10, 10)
	if err != nil || len(pending) != 2 {
		t.Fatalf("pendientes: %+v %v", pending, err)
	}
	if pending, _ := repo.PendingWebhookEvents(ctx, time.Now().Add(time.Minute), 1, 10); len(pending) != 1 || pending[0].ID != other.ID {
		t.Fatalf("con el tope de intentos: %+v", pending)
	}

	// Una transferencia reservada y la cuenta del vendedor.
	seller := uuid.NewString()
	if _, err := db.ExecContext(ctx, `INSERT INTO users (id) VALUES ($1)`, seller); err != nil {
		t.Fatal(err)
	}
	account, err := accounts.SaveConnected(ctx, domain.PaymentAccount{UserID: seller, Provider: domain.PaymentProviderMercadoPago,
		ProviderUserID: "555", Country: "UY", AccessTokenEnc: "sb1.1.access", LiveMode: true})
	if err != nil {
		t.Fatal(err)
	}
	found, err := accounts.GetByProviderUserID(ctx, domain.PaymentProviderMercadoPago, "555")
	if err != nil || found.ID != account.ID || found.UserID != seller {
		t.Fatalf("cuenta por user_id: %+v %v", found, err)
	}
	if _, err := accounts.GetByProviderUserID(ctx, domain.PaymentProviderMercadoPago, "999"); err != domain.ErrPaymentAccountNotFound {
		t.Fatalf("cuenta desconocida: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	currency, face, tier, fee := "UYU", 1500.0, "General", 180.0
	transfer := &domain.Transfer{ID: uuid.NewString(), EventID: uuid.NewString(), SellerID: seller, Status: domain.TransferStatusAvailable,
		PriceAgreed: 1200, CreatedAt: now, UpdatedAt: now, Currency: &currency, FaceValue: &face, TicketTierName: &tier, ServiceFee: &fee}
	if ok, err := transfers.CreatePublished(ctx, transfer, 0); err != nil || !ok {
		t.Fatalf("publicar: %v %v", ok, err)
	}
	if got, err := transfers.Reserve(ctx, transfer.ID, "buyer-1", "chat-1", now.Add(15*time.Minute), now); err != nil || got == nil {
		t.Fatalf("reservar: %v", err)
	}

	// Efectivo: pendiente, después rechazado → vuelve a la venta.
	if ok, err := transfers.MarkPaymentPending(ctx, transfer.ID, "buyer-2"); err != nil || ok {
		t.Fatalf("otro comprador no la pasa a pendiente: %v %v", ok, err)
	}
	if ok, err := transfers.MarkPaymentPending(ctx, transfer.ID, "buyer-1"); err != nil || !ok {
		t.Fatalf("pendiente: %v %v", ok, err)
	}
	if got, _ := transfers.GetTransferByID(ctx, transfer.ID); got.Status != domain.TransferStatusPaymentPending || got.ReservedUntil != nil {
		t.Fatalf("pendiente distinta: %+v", got)
	}
	if ok, err := transfers.ReleasePendingPayment(ctx, transfer.ID, "buyer-1"); err != nil || !ok {
		t.Fatalf("liberar pendiente: %v %v", ok, err)
	}
	if got, _ := transfers.GetTransferByID(ctx, transfer.ID); got.Status != domain.TransferStatusAvailable || got.BuyerID != nil || got.ChatID != nil {
		t.Fatalf("liberada distinta: %+v", got)
	}

	// Aprobado: PAID con el plazo de entrega; una sola vez.
	if _, err := transfers.Reserve(ctx, transfer.ID, "buyer-1", "chat-1", now.Add(15*time.Minute), now); err != nil {
		t.Fatal(err)
	}
	due := now.Add(24 * time.Hour)
	if ok, err := transfers.MarkPaid(ctx, transfer.ID, "buyer-2", due); err != nil || ok {
		t.Fatalf("otro comprador no la paga: %v %v", ok, err)
	}
	if ok, err := transfers.MarkPaid(ctx, transfer.ID, "buyer-1", due); err != nil || !ok {
		t.Fatalf("pagar: %v %v", ok, err)
	}
	if ok, _ := transfers.MarkPaid(ctx, transfer.ID, "buyer-1", due); ok {
		t.Fatal("ya paga: el segundo UPDATE no cambia nada")
	}
	paid, err := transfers.GetTransferByID(ctx, transfer.ID)
	if err != nil || paid.Status != domain.TransferStatusPaid || paid.DeliveryDueAt == nil || !paid.DeliveryDueAt.Equal(due) || paid.ReservedUntil != nil {
		t.Fatalf("paga distinta: %+v %v", paid, err)
	}

	// Pagos: el mismo pago se actualiza; la cuenta no se pisa con NULL.
	approvedAt := now.Add(time.Minute)
	providerFee, marketplaceFee := 100.88, 79.12
	payment := domain.Payment{TransferID: transfer.ID, Provider: domain.PaymentProviderMercadoPago, ProviderPaymentID: "987",
		SellerAccountID: &account.ID, ProviderUserID: "555", Status: "pending", Amount: 1380, Currency: "UYU",
		Raw: json.RawMessage(`{"id":987,"status":"pending"}`)}
	saved, err := repo.UpsertPayment(ctx, payment)
	if err != nil || saved.ID == "" || saved.Status != "pending" || saved.ProviderFee != nil || saved.ApprovedAt != nil {
		t.Fatalf("pago pendiente: %+v %v", saved, err)
	}
	payment.Status, payment.StatusDetail, payment.ApprovedAt = "approved", "accredited", &approvedAt
	payment.ProviderFee, payment.MarketplaceFee, payment.Raw = &providerFee, &marketplaceFee, nil
	updated, err := repo.UpsertPayment(ctx, payment)
	if err != nil || updated.ID != saved.ID || updated.Status != "approved" || updated.StatusDetail != "accredited" ||
		*updated.ProviderFee != 100.88 || *updated.MarketplaceFee != 79.12 || !updated.ApprovedAt.Equal(approvedAt) ||
		string(updated.Raw) != `{"id": 987, "status": "pending"}` || *updated.SellerAccountID != account.ID {
		t.Fatalf("pago aprobado: %+v %v (raw %s)", updated, err, updated.Raw)
	}
	if dup, err := repo.HasEarlierApprovedPayment(ctx, transfer.ID, "987", "", &approvedAt); err != nil || dup {
		t.Fatalf("un solo pago aprobado: %v %v", dup, err)
	}
	// Un segundo pago aprobado después: el repetido es ese, no el primero.
	second := payment
	secondAt := approvedAt.Add(time.Minute)
	second.ProviderPaymentID, second.ApprovedAt = "988", &secondAt
	secondSaved, err := repo.UpsertPayment(ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id   string
		at   *time.Time
		want bool
	}{{"987", &approvedAt, false}, {"988", &secondAt, true}, {"987", nil, true}} {
		if dup, err := repo.HasEarlierApprovedPayment(ctx, transfer.ID, tc.id, "", tc.at); err != nil || dup != tc.want {
			t.Fatalf("pago doble %s: %v %v", tc.id, dup, err)
		}
	}

	// Reembolsos: uno por clave.
	key := domain.RefundIdempotencyKey(domain.RefundReasonDuplicatePayment, "988")
	refund, err := repo.CreateRefund(ctx, domain.Refund{PaymentID: secondSaved.ID, Amount: 1380, Reason: domain.RefundReasonDuplicatePayment, IdempotencyKey: key})
	if err != nil || refund.ID == "" || refund.Status != domain.RefundStatusPending {
		t.Fatalf("reembolso: %+v %v", refund, err)
	}
	sameRefund, err := repo.CreateRefund(ctx, domain.Refund{PaymentID: secondSaved.ID, Amount: 1380, Reason: domain.RefundReasonDuplicatePayment, IdempotencyKey: key})
	if err != nil || sameRefund.ID != refund.ID {
		t.Fatalf("el mismo reembolso: %+v %v", sameRefund, err)
	}
	providerRefund := "mp-ref-1"
	if err := repo.FinishRefund(ctx, refund.ID, &providerRefund, domain.RefundStatusApproved, nil); err != nil {
		t.Fatal(err)
	}
	finished, err := repo.CreateRefund(ctx, domain.Refund{PaymentID: secondSaved.ID, Amount: 1380, Reason: domain.RefundReasonDuplicatePayment, IdempotencyKey: key})
	if err != nil || finished.Status != domain.RefundStatusApproved || finished.ProviderRefundID == nil || *finished.ProviderRefundID != "mp-ref-1" {
		t.Fatalf("reembolso aprobado: %+v %v", finished, err)
	}

	// El pago que pagó la entrada: el primero aprobado sin reembolso. 988 tiene uno: queda 987.
	kept, err := repo.GetKeptPayment(ctx, transfer.ID)
	if err != nil || kept.ProviderPaymentID != "987" {
		t.Fatalf("pago de la entrada: %+v %v", kept, err)
	}
	// Su propio reembolso de transferencia, aunque quede pendiente, no lo saca: así se reintenta con la misma clave.
	if _, err := repo.CreateRefund(ctx, domain.Refund{PaymentID: kept.ID, Amount: 1380, Reason: domain.RefundReasonNotDelivered,
		IdempotencyKey: domain.TransferRefundIdempotencyKey("987")}); err != nil {
		t.Fatal(err)
	}
	if again, err := repo.GetKeptPayment(ctx, transfer.ID); err != nil || again.ProviderPaymentID != "987" {
		t.Fatalf("con el reembolso de la transferencia pendiente: %+v %v", again, err)
	}
	// Uno por otro motivo (pago tarde) sí.
	if _, err := repo.CreateRefund(ctx, domain.Refund{PaymentID: kept.ID, Amount: 1380, Reason: domain.RefundReasonLatePayment,
		IdempotencyKey: domain.RefundIdempotencyKey(domain.RefundReasonLatePayment, "987")}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.GetKeptPayment(ctx, transfer.ID); err != domain.ErrPaymentNotFound {
		t.Fatalf("todos devueltos: %v", err)
	}
	if dup, err := repo.HasEarlierApprovedPayment(ctx, transfer.ID, "988", "", &secondAt); err != nil || dup {
		t.Fatalf("un pago devuelto no cuenta como anterior: %v %v", dup, err)
	}

	// Pago repetido: solo cuenta uno anterior del mismo comprador (la metadata queda en raw).
	dupTransfer := &domain.Transfer{ID: uuid.NewString(), EventID: uuid.NewString(), SellerID: seller, Status: domain.TransferStatusAvailable,
		PriceAgreed: 1200, CreatedAt: now, UpdatedAt: now, Currency: &currency, FaceValue: &face, TicketTierName: &tier, ServiceFee: &fee}
	if ok, err := transfers.CreatePublished(ctx, dupTransfer, 0); err != nil || !ok {
		t.Fatalf("publicar: %v %v", ok, err)
	}
	early, late := now.Add(time.Minute), now.Add(2*time.Minute)
	for _, p := range []domain.Payment{
		{TransferID: dupTransfer.ID, Provider: domain.PaymentProviderMercadoPago, ProviderPaymentID: "500", ProviderUserID: "555", Status: "approved",
			Amount: 1380, Currency: "UYU", ApprovedAt: &early, Raw: json.RawMessage(`{"id":500,"metadata":{"buyer_id":"buyer-late"}}`)},
		{TransferID: dupTransfer.ID, Provider: domain.PaymentProviderMercadoPago, ProviderPaymentID: "501", ProviderUserID: "555", Status: "approved",
			Amount: 1380, Currency: "UYU", ApprovedAt: &late, Raw: json.RawMessage(`{"id":501,"metadata":{"buyer_id":"buyer-1"}}`)},
	} {
		saved, err := repo.UpsertPayment(ctx, p)
		if err != nil || saved.BuyerID != map[string]string{"500": "buyer-late", "501": "buyer-1"}[p.ProviderPaymentID] {
			t.Fatalf("comprador de la metadata: %+v %v", saved, err)
		}
	}
	if dup, err := repo.HasEarlierApprovedPayment(ctx, dupTransfer.ID, "501", "buyer-1", &late); err != nil || dup {
		t.Fatalf("el pago de otro comprador no lo hace repetido: %v %v", dup, err)
	}
	if dup, err := repo.HasEarlierApprovedPayment(ctx, dupTransfer.ID, "501", "buyer-late", &late); err != nil || !dup {
		t.Fatalf("del mismo comprador sí: %v %v", dup, err)
	}

	// Entrega: solo el vendedor, solo paga; sin archivo queda sin link.
	ticketKey := domain.TransferTicketPrefix(transfer.ID) + uuid.NewString() + ".pdf"
	autoComplete := now.Add(72 * time.Hour)
	if ok, err := transfers.MarkTicketSent(ctx, transfer.ID, uuid.NewString(), &ticketKey, autoComplete); err != nil || ok {
		t.Fatalf("otro usuario no entrega: %v %v", ok, err)
	}
	if ok, err := transfers.MarkTicketSent(ctx, transfer.ID, seller, &ticketKey, autoComplete); err != nil || !ok {
		t.Fatalf("entregar: %v %v", ok, err)
	}
	if ok, _ := transfers.MarkTicketSent(ctx, transfer.ID, seller, nil, autoComplete); ok {
		t.Fatal("ya entregada")
	}
	sent, err := transfers.GetTransferByID(ctx, transfer.ID)
	if err != nil || sent.Status != domain.TransferStatusTicketSent || sent.TicketFileURL == nil || *sent.TicketFileURL != ticketKey ||
		sent.AutoCompleteAt == nil || !sent.AutoCompleteAt.Equal(autoComplete) {
		t.Fatalf("entregada distinta: %+v %v", sent, err)
	}
}

// Las consultas de los trabajos programados (B9).
func TestTransferJobQueriesPostgresIntegration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db := openPaymentsTestSchema(t, ctx)
	repo := NewPaymentRepository(db)
	transfers := NewTransferRepository(db)
	accounts := NewPaymentAccountRepository(db)

	seller := uuid.NewString()
	if _, err := db.ExecContext(ctx, `INSERT INTO users (id) VALUES ($1)`, seller); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	currency, face, tier, fee := "UYU", 1500.0, "General", 180.0
	publish := func() string {
		t.Helper()
		tr := &domain.Transfer{ID: uuid.NewString(), EventID: uuid.NewString(), SellerID: seller, Status: domain.TransferStatusAvailable,
			PriceAgreed: 1200, CreatedAt: now, UpdatedAt: now, Currency: &currency, FaceValue: &face, TicketTierName: &tier, ServiceFee: &fee}
		if ok, err := transfers.CreatePublished(ctx, tr, 0); err != nil || !ok {
			t.Fatalf("publicar: %v %v", ok, err)
		}
		return tr.ID
	}
	reserve := func(id string, until time.Time) {
		t.Helper()
		if got, err := transfers.Reserve(ctx, id, "buyer-1", "chat-1", until, now.Add(-time.Hour)); err != nil || got == nil {
			t.Fatalf("reservar: %v", err)
		}
	}

	// Reservas: solo las vencidas antes del corte.
	expired, current := publish(), publish()
	reserve(expired, now.Add(-10*time.Minute))
	reserve(current, now.Add(10*time.Minute))
	released, err := transfers.ReleaseExpiredReservations(ctx, now, 10)
	if err != nil || len(released) != 1 || released[0].ID != expired || released[0].Status != domain.TransferStatusAvailable ||
		released[0].BuyerID != nil || released[0].ChatID != nil || released[0].ReservedUntil != nil {
		t.Fatalf("liberadas: %+v %v", released, err)
	}
	if again, err := transfers.ReleaseExpiredReservations(ctx, now, 10); err != nil || len(again) != 0 {
		t.Fatalf("segunda vuelta: %+v %v", again, err)
	}
	if got, _ := transfers.GetTransferByID(ctx, current); got.Status != domain.TransferStatusReserved {
		t.Fatalf("vigente: %s", got.Status)
	}

	// Entregas atrasadas: pagas con el plazo vencido.
	overdue, onTime := publish(), publish()
	for id, due := range map[string]time.Time{overdue: now.Add(-time.Minute), onTime: now.Add(time.Hour)} {
		reserve(id, now.Add(10*time.Minute))
		if ok, err := transfers.MarkPaid(ctx, id, "buyer-1", due); err != nil || !ok {
			t.Fatalf("pagar: %v %v", ok, err)
		}
	}
	if ids, err := transfers.ListOverdueDeliveries(ctx, now, 10); err != nil || len(ids) != 1 || ids[0] != overdue {
		t.Fatalf("atrasadas: %v %v", ids, err)
	}
	// Recordatorio: vence en las próximas 3 h y pagada hace más de 1 h (updated_at es de recién: con un corte futuro sí).
	if soon, err := transfers.ListDeliveriesDueSoon(ctx, now, now.Add(3*time.Hour), now.Add(-time.Hour), 10); err != nil || len(soon) != 0 {
		t.Fatalf("recién pagadas: %+v %v", soon, err)
	}
	if soon, err := transfers.ListDeliveriesDueSoon(ctx, now, now.Add(3*time.Hour), now.Add(time.Hour), 10); err != nil || len(soon) != 1 || soon[0].ID != onTime {
		t.Fatalf("por vencer: %+v %v", soon, err)
	}

	// Completar: enviadas con el plazo vencido; las disputadas no.
	for id, at := range map[string]time.Time{overdue: now.Add(-time.Minute), onTime: now.Add(-time.Minute)} {
		if ok, err := transfers.MarkTicketSent(ctx, id, seller, nil, at); err != nil || !ok {
			t.Fatalf("enviar: %v %v", ok, err)
		}
	}
	if ok, err := transfers.UpdateStatus(ctx, onTime, []domain.TransferStatus{domain.TransferStatusTicketSent}, domain.TransferStatusDisputed, nil); err != nil || !ok {
		t.Fatalf("disputar: %v %v", ok, err)
	}
	completed, err := transfers.CompleteDue(ctx, now, 10)
	if err != nil || len(completed) != 1 || completed[0].ID != overdue || completed[0].Status != domain.TransferStatusCompleted {
		t.Fatalf("completadas: %+v %v", completed, err)
	}
	if again, _ := transfers.CompleteDue(ctx, now, 10); len(again) != 0 {
		t.Fatalf("segunda vuelta: %+v", again)
	}

	// Conciliación: las que cambiaron hace poco.
	candidates, err := transfers.ListReconcileCandidates(ctx, now.Add(-time.Hour), 50)
	if err != nil || len(candidates) != 4 {
		t.Fatalf("candidatas: %d %v", len(candidates), err)
	}
	if none, _ := transfers.ListReconcileCandidates(ctx, now.Add(time.Hour), 50); len(none) != 0 {
		t.Fatalf("fuera de la ventana: %d", len(none))
	}
	for _, id := range []string{"700", "701"} {
		if _, err := repo.UpsertPayment(ctx, domain.Payment{TransferID: overdue, Provider: domain.PaymentProviderMercadoPago, ProviderPaymentID: id,
			ProviderUserID: "555", Status: "approved", Amount: 1380, Currency: "UYU"}); err != nil {
			t.Fatal(err)
		}
	}
	if payments, err := repo.ListPayments(ctx, overdue); err != nil || len(payments) != 2 || payments[0].ProviderPaymentID != "700" {
		t.Fatalf("pagos: %+v %v", payments, err)
	}

	// Tokens que vencen pronto: activas, con refresh token y vencimiento antes del corte.
	refresh := "sb1.1.refresh"
	soon := now.Add(10 * 24 * time.Hour)
	if _, err := accounts.SaveConnected(ctx, domain.PaymentAccount{UserID: seller, Provider: domain.PaymentProviderMercadoPago,
		ProviderUserID: "555", Country: "UY", AccessTokenEnc: "sb1.1.access", RefreshTokenEnc: &refresh, ExpiresAt: &soon, LiveMode: true}); err != nil {
		t.Fatal(err)
	}
	if list, err := accounts.ListExpiring(ctx, domain.PaymentProviderMercadoPago, now.Add(15*24*time.Hour), 10); err != nil || len(list) != 1 || list[0].UserID != seller {
		t.Fatalf("por vencer: %+v %v", list, err)
	}
	if list, _ := accounts.ListExpiring(ctx, domain.PaymentProviderMercadoPago, now.Add(5*24*time.Hour), 10); len(list) != 0 {
		t.Fatalf("todavía no: %+v", list)
	}
}

// Disputas (B10).
func TestTransferDisputePostgresIntegration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db := openPaymentsTestSchema(t, ctx)
	transfers := NewTransferRepository(db)
	disputes := NewTransferDisputeRepository(db)

	seller, buyer, admin := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, id := range []string{seller, buyer, admin} {
		if _, err := db.ExecContext(ctx, `INSERT INTO users (id) VALUES ($1)`, id); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	currency, face, tier, fee := "UYU", 1500.0, "General", 180.0
	tr := &domain.Transfer{ID: uuid.NewString(), EventID: uuid.NewString(), SellerID: seller, Status: domain.TransferStatusAvailable,
		PriceAgreed: 1200, CreatedAt: now, UpdatedAt: now, Currency: &currency, FaceValue: &face, TicketTierName: &tier, ServiceFee: &fee}
	if ok, err := transfers.CreatePublished(ctx, tr, 0); err != nil || !ok {
		t.Fatalf("publicar: %v %v", ok, err)
	}
	if _, err := transfers.Reserve(ctx, tr.ID, buyer, "chat-1", now.Add(15*time.Minute), now); err != nil {
		t.Fatal(err)
	}
	if ok, err := transfers.MarkPaid(ctx, tr.ID, buyer, now.Add(24*time.Hour)); err != nil || !ok {
		t.Fatalf("pagar: %v %v", ok, err)
	}
	due := now.Add(48 * time.Hour)
	evidence := domain.TransferDisputeEvidencePrefix(tr.ID) + uuid.NewString() + ".pdf"
	open := domain.TransferDispute{TransferID: tr.ID, OpenedBy: buyer, Reason: "La entrada no pasó", BuyerEvidence: []string{evidence}, SellerReplyDueAt: &due}

	// Paga sin enviar: no se puede reclamar todavía.
	if _, err := disputes.OpenDispute(ctx, open, now); !errors.Is(err, domain.ErrTransferInvalidTransition) {
		t.Fatalf("sin enviar: %v", err)
	}
	if ok, err := transfers.MarkTicketSent(ctx, tr.ID, seller, nil, now.Add(time.Hour)); err != nil || !ok {
		t.Fatalf("enviar: %v %v", ok, err)
	}
	if _, err := disputes.GetLatestDispute(ctx, tr.ID); !errors.Is(err, domain.ErrDisputeNotFound) {
		t.Fatalf("sin disputa: %v", err)
	}
	// Otro usuario o pasado el plazo: no.
	other := open
	other.OpenedBy = seller
	if _, err := disputes.OpenDispute(ctx, other, now); !errors.Is(err, domain.ErrTransferInvalidTransition) {
		t.Fatalf("otro usuario: %v", err)
	}
	if _, err := disputes.OpenDispute(ctx, open, now.Add(2*time.Hour)); !errors.Is(err, domain.ErrTransferInvalidTransition) {
		t.Fatalf("vencido: %v", err)
	}
	opened, err := disputes.OpenDispute(ctx, open, now)
	if err != nil || opened.ID == "" || opened.Reason != "La entrada no pasó" || len(opened.BuyerEvidence) != 1 ||
		opened.BuyerEvidence[0] != evidence || len(opened.SellerEvidence) != 0 || !opened.Open() {
		t.Fatalf("abrir: %+v %v", opened, err)
	}
	if got, _ := transfers.GetTransferByID(ctx, tr.ID); got.Status != domain.TransferStatusDisputed {
		t.Fatalf("estado: %s", got.Status)
	}
	if _, err := disputes.OpenDispute(ctx, open, now); !errors.Is(err, domain.ErrTransferInvalidTransition) {
		t.Fatalf("dos veces: %v", err)
	}

	// Respuesta del vendedor: una vez y en plazo.
	if ok, err := disputes.ReplyDispute(ctx, opened.ID, "Tarde", nil, due.Add(time.Minute)); err != nil || ok {
		t.Fatalf("vencida: %v %v", ok, err)
	}
	sellerEvidence := domain.TransferDisputeEvidencePrefix(tr.ID) + uuid.NewString() + ".png"
	if ok, err := disputes.ReplyDispute(ctx, opened.ID, "Se la transferí", []string{sellerEvidence}, now); err != nil || !ok {
		t.Fatalf("responder: %v %v", ok, err)
	}
	if ok, _ := disputes.ReplyDispute(ctx, opened.ID, "Otra", nil, now); ok {
		t.Fatal("una sola vez")
	}

	cases, err := disputes.ListDisputeCases(ctx, true, 10)
	if err != nil || len(cases) != 1 || cases[0].Dispute.ID != opened.ID || cases[0].Transfer.ID != tr.ID ||
		cases[0].Transfer.Status != domain.TransferStatusDisputed || cases[0].Dispute.SellerReply == nil || len(cases[0].Dispute.SellerEvidence) != 1 {
		t.Fatalf("abiertas: %+v %v", cases, err)
	}

	// Decisión: una sola vez, queda quién y por qué.
	if ok, err := disputes.ResolveDispute(ctx, opened.ID, domain.DisputeResolutionRefund, "Era de otra fecha", admin, now); err != nil || !ok {
		t.Fatalf("resolver: %v %v", ok, err)
	}
	if ok, _ := disputes.ResolveDispute(ctx, opened.ID, domain.DisputeResolutionRelease, "Otra", admin, now); ok {
		t.Fatal("ya resuelta")
	}
	resolved, err := disputes.GetLatestDispute(ctx, tr.ID)
	if err != nil || resolved.Open() || resolved.Resolution == nil || *resolved.Resolution != "refund" || resolved.ResolvedBy == nil ||
		*resolved.ResolvedBy != admin || resolved.ResolutionNote == nil || *resolved.ResolutionNote != "Era de otra fecha" {
		t.Fatalf("resuelta: %+v %v", resolved, err)
	}
	if open, _ := disputes.ListDisputeCases(ctx, true, 10); len(open) != 0 {
		t.Fatalf("abiertas: %+v", open)
	}
	if done, err := disputes.ListDisputeCases(ctx, false, 10); err != nil || len(done) != 1 {
		t.Fatalf("resueltas: %+v %v", done, err)
	}
}
