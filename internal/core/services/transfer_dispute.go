package services

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"

	"github.com/google/uuid"
)

// Disputas (B10): el comprador reclama una entrada enviada, el vendedor responde en 48 h y un ADMIN decide si se
// devuelve el pago (refund) o se libera al vendedor (release). Mientras está DISPUTED no se completa sola (B9).

// TransferDisputeNotifier avisa al soporte que hay una disputa para decidir (email.ReportNotifier lo cumple).
type TransferDisputeNotifier interface {
	SendTransferDisputeNotification(ctx context.Context, dispute domain.TransferDispute) error
}

// TransferDisputes es lo que hace falta para las disputas. Sin esto, los endpoints responden "no disponible".
type TransferDisputes struct {
	Repo     ports.TransferDisputeRepository
	Notifier TransferDisputeNotifier
}

// WithDisputes prende las disputas.
func WithDisputes(service ports.TransferService, disputes TransferDisputes) ports.TransferService {
	if s, ok := service.(*transferService); ok && disputes.Repo != nil {
		s.disputes = &disputes
	}
	return service
}

// ErrDisputesUnavailable: el servidor no tiene las disputas configuradas.
var ErrDisputesUnavailable = errors.New("transfer disputes are not configured")

func (s *transferService) disputesRepo() (ports.TransferDisputeRepository, error) {
	if s.disputes == nil || s.disputes.Repo == nil {
		return nil, ErrDisputesUnavailable
	}
	return s.disputes.Repo, nil
}

// uploadDisputeEvidence sube los archivos a la carpeta privada de la transferencia y devuelve sus claves.
func (s *transferService) uploadDisputeEvidence(ctx context.Context, transferID string, files []domain.TicketUpload) ([]string, error) {
	if len(files) > domain.TransferDisputeMaxFiles {
		return nil, domain.ErrDisputeTooManyFiles
	}
	keys := make([]string, 0, len(files))
	if len(files) == 0 {
		return keys, nil
	}
	if s.tickets == nil {
		return nil, domain.ErrTicketStorageUnavailable
	}
	for _, f := range files {
		key := domain.TransferDisputeEvidencePrefix(transferID) + uuid.NewString() + "." + f.Ext
		if _, err := s.tickets.UploadToS3(ctx, bytes.NewReader(f.Data), key, f.ContentType); err != nil {
			return nil, fmt.Errorf("uploading dispute evidence: %w", err)
		}
		keys = append(keys, key)
	}
	return keys, nil
}

// presentDispute cambia las claves de la evidencia por links firmados. Si no se puede firmar, la evidencia no se muestra.
func (s *transferService) presentDispute(ctx context.Context, d *domain.TransferDispute) {
	sign := func(keys []string) []string {
		urls := make([]string, 0, len(keys))
		for _, key := range keys {
			if s.tickets == nil || !domain.IsTransferDisputeEvidenceKey(d.TransferID, key) {
				continue
			}
			url, err := s.tickets.GenerateViewUrl(ctx, key, ticketViewTTL)
			if err != nil {
				log.Printf("transfers: signing dispute evidence of %s: %v", d.TransferID, err)
				continue
			}
			urls = append(urls, url)
		}
		return urls
	}
	d.BuyerEvidence = sign(d.BuyerEvidence)
	d.SellerEvidence = sign(d.SellerEvidence)
}

// OpenDispute: el comprador reclama la entrada enviada (POST /v1/transfers/{id}/dispute). Hasta que se complete sola
// (auto_complete_at, 24 h después del evento). Pasa a DISPUTED, el vendedor tiene 48 h para responder.
func (s *transferService) OpenDispute(ctx context.Context, transferID, buyerID, reason string, files []domain.TicketUpload) (*domain.TransferDispute, error) {
	repo, err := s.disputesRepo()
	if err != nil {
		return nil, err
	}
	transfer, err := s.transferRepo.GetTransferByID(ctx, transferID)
	if err != nil {
		return nil, err
	}
	now := s.now()
	if err := domain.CheckDisputeOpening(transfer, buyerID, now); err != nil {
		return nil, err
	}
	reason, err = domain.CleanDisputeText(reason, domain.TransferDisputeMinReason, domain.TransferDisputeMaxText)
	if err != nil {
		return nil, err
	}
	evidence, err := s.uploadDisputeEvidence(ctx, transfer.ID, files)
	if err != nil {
		return nil, err
	}
	due := now.Add(domain.TransferDisputeReplyWindow)
	dispute, err := repo.OpenDispute(ctx, domain.TransferDispute{TransferID: transfer.ID, OpenedBy: buyerID, Reason: reason,
		BuyerEvidence: evidence, SellerReplyDueAt: &due}, now)
	if err != nil {
		return nil, err
	}

	s.postTransferSystemMessage(ctx, transfer, domain.TransferStatusDisputed, "[Reclamo abierto]")
	s.notifyDispute(ctx, transfer.SellerID, "transfer.disputed", dispute, "Reclamaron una entrada que vendiste",
		"El comprador dice que hubo un problema con la entrada. Tenés 48 h para responder con tu versión y pruebas.")
	if s.disputes.Notifier != nil {
		if err := s.disputes.Notifier.SendTransferDisputeNotification(ctx, *dispute); err != nil {
			log.Printf("transfers: emailing support about dispute %s: %v", dispute.ID, err)
		}
	}
	s.presentDispute(ctx, dispute)
	return dispute, nil
}

// ReplyDispute: el vendedor responde una vez, dentro de las 48 h (POST /v1/transfers/{id}/dispute/reply).
func (s *transferService) ReplyDispute(ctx context.Context, transferID, sellerID, reply string, files []domain.TicketUpload) (*domain.TransferDispute, error) {
	repo, err := s.disputesRepo()
	if err != nil {
		return nil, err
	}
	transfer, err := s.transferRepo.GetTransferByID(ctx, transferID)
	if err != nil {
		return nil, err
	}
	if transfer.SellerID != sellerID {
		return nil, domain.ErrTransferForbidden
	}
	dispute, err := repo.GetLatestDispute(ctx, transfer.ID)
	if err != nil {
		return nil, err
	}
	now := s.now()
	if err := domain.CheckDisputeReply(transfer, dispute, sellerID, now); err != nil {
		return nil, err
	}
	reply, err = domain.CleanDisputeText(reply, 1, domain.TransferDisputeMaxText)
	if err != nil {
		return nil, err
	}
	evidence, err := s.uploadDisputeEvidence(ctx, transfer.ID, files)
	if err != nil {
		return nil, err
	}
	changed, err := repo.ReplyDispute(ctx, dispute.ID, reply, evidence, now)
	if err != nil {
		return nil, err
	}
	if !changed {
		// Respondió en otro pedido, se resolvió o venció el plazo mientras tanto.
		return nil, domain.ErrDisputeReplyClosed
	}
	if transfer.BuyerID != nil {
		s.notifyDispute(ctx, *transfer.BuyerID, "transfer.dispute_reply", dispute, "El vendedor respondió tu reclamo",
			"El equipo de root va a revisar las dos versiones y te avisa lo que decide.")
	}
	updated, err := repo.GetLatestDispute(ctx, transfer.ID)
	if err != nil {
		return nil, err
	}
	s.presentDispute(ctx, updated)
	return updated, nil
}

// GetDispute: la última disputa de la transferencia, para el comprador y el vendedor (GET /v1/transfers/{id}/dispute).
func (s *transferService) GetDispute(ctx context.Context, transferID, viewerID string) (*domain.TransferDispute, error) {
	repo, err := s.disputesRepo()
	if err != nil {
		return nil, err
	}
	transfer, err := s.transferRepo.GetTransferByID(ctx, transferID)
	if err != nil {
		return nil, err
	}
	if transfer.SellerID != viewerID && (transfer.BuyerID == nil || *transfer.BuyerID != viewerID) {
		return nil, domain.ErrTransferForbidden
	}
	dispute, err := repo.GetLatestDispute(ctx, transfer.ID)
	if err != nil {
		return nil, err
	}
	s.presentDispute(ctx, dispute)
	return dispute, nil
}

// ListDisputes: el panel de ADMIN (GET /v1/admin/transfers/disputes). Las abiertas, de la más vieja a la más nueva, o
// las resueltas. La entrada enviada y la evidencia van con links firmados.
func (s *transferService) ListDisputes(ctx context.Context, open bool) ([]domain.TransferDisputeCase, error) {
	repo, err := s.disputesRepo()
	if err != nil {
		return nil, err
	}
	cases, err := repo.ListDisputeCases(ctx, open, 100)
	if err != nil {
		return nil, err
	}
	for i := range cases {
		s.presentDispute(ctx, &cases[i].Dispute)
		// El ADMIN ve la entrada enviada como la ve el comprador.
		if buyer := cases[i].Transfer.BuyerID; buyer != nil {
			s.presentTransfer(ctx, &cases[i].Transfer, *buyer)
		} else {
			cases[i].Transfer.TicketFileURL = nil
		}
	}
	if cases == nil {
		cases = []domain.TransferDisputeCase{}
	}
	return cases, nil
}

// ResolveDispute: un ADMIN decide (POST /v1/admin/transfers/{id}/resolve). refund devuelve el pago desde la cuenta del
// vendedor; release completa la venta. Primero se hace lo decidido y después se anota la decisión: si algo falla a la
// mitad, se puede repetir (devolver y completar no hacen nada la segunda vez).
func (s *transferService) ResolveDispute(ctx context.Context, transferID, adminID, resolution, note string) (*domain.TransferDispute, error) {
	repo, err := s.disputesRepo()
	if err != nil {
		return nil, err
	}
	if !domain.ValidDisputeResolution(resolution) {
		return nil, domain.ErrDisputeInvalidResolution
	}
	note, err = domain.CleanDisputeText(note, 1, domain.TransferDisputeMaxNoteChars)
	if err != nil {
		return nil, err
	}
	transfer, err := s.transferRepo.GetTransferByID(ctx, transferID)
	if err != nil {
		return nil, err
	}
	dispute, err := repo.GetLatestDispute(ctx, transfer.ID)
	if err != nil {
		return nil, err
	}
	if !dispute.Open() {
		return nil, domain.ErrDisputeAlreadyResolved
	}

	switch resolution {
	case domain.DisputeResolutionRefund:
		if err := s.RefundTransfer(ctx, transfer.ID, domain.RefundReasonDispute, &adminID); err != nil {
			return nil, err
		}
	case domain.DisputeResolutionRelease:
		if transfer.Status != domain.TransferStatusCompleted {
			changed, err := s.transferRepo.UpdateStatus(ctx, transfer.ID, []domain.TransferStatus{domain.TransferStatusDisputed}, domain.TransferStatusCompleted, nil)
			if err != nil {
				return nil, err
			}
			if !changed {
				return nil, fmt.Errorf("%w: transfer is no longer disputed", domain.ErrTransferInvalidTransition)
			}
			s.postTransferSystemMessage(ctx, transfer, domain.TransferStatusCompleted, "[Reclamo resuelto]")
		}
	}

	resolved, err := repo.ResolveDispute(ctx, dispute.ID, resolution, note, adminID, s.now())
	if err != nil {
		return nil, err
	}
	if !resolved {
		return nil, domain.ErrDisputeAlreadyResolved
	}
	if resolution == domain.DisputeResolutionRelease {
		// El reembolso ya les avisa a los dos (transfer.refunded).
		s.notifyDispute(ctx, transfer.SellerID, "transfer.dispute_resolved", dispute, "Se resolvió el reclamo",
			"El equipo de root revisó el reclamo y la venta quedó completada.")
		if transfer.BuyerID != nil {
			s.notifyDispute(ctx, *transfer.BuyerID, "transfer.dispute_resolved", dispute, "Se resolvió tu reclamo",
				"El equipo de root revisó las dos versiones y decidió no devolver el pago.")
		}
	}
	updated, err := repo.GetLatestDispute(ctx, transfer.ID)
	if err != nil {
		return nil, err
	}
	s.presentDispute(ctx, updated)
	return updated, nil
}

// notifyDispute: la clave de deduplicación lleva la disputa.
func (s *transferService) notifyDispute(ctx context.Context, userID, kind string, d *domain.TransferDispute, title, body string) {
	if s.notifications == nil || userID == "" {
		return
	}
	_ = s.notifications.Publish(ctx, domain.NotificationInput{UserID: userID, Type: kind, Category: domain.NotificationAccount,
		Title: title, Body: body, Data: map[string]string{"transfer_id": d.TransferID},
		DedupeKey: kind + ":" + d.ID + ":" + userID})
}
