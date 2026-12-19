package domain

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

// Disputas (B10): el comprador reclama una entrada enviada (no anda, es de otro, no la recibió), el vendedor responde
// y un ADMIN decide: devolver el pago (refund) o liberarlo al vendedor (release).

const (
	DisputeResolutionRefund  = "refund"
	DisputeResolutionRelease = "release"

	// TransferDisputeReplyWindow: lo que tiene el vendedor para responder.
	TransferDisputeReplyWindow = 48 * time.Hour
	// Evidencia: hasta 5 archivos por lado (capturas, PDF), y textos acotados.
	TransferDisputeMaxFiles     = 5
	TransferDisputeMinReason    = 10
	TransferDisputeMaxText      = 2000
	TransferDisputeMaxNoteChars = 1000
)

var (
	ErrDisputeNotFound          = errors.New("dispute not found")
	ErrDisputeWindowClosed      = errors.New("dispute window closed")
	ErrDisputeReplyClosed       = errors.New("dispute reply window closed")
	ErrDisputeAlreadyReplied    = errors.New("dispute already replied")
	ErrDisputeAlreadyResolved   = errors.New("dispute already resolved")
	ErrDisputeInvalidText       = errors.New("dispute text is too short or too long")
	ErrDisputeTooManyFiles      = errors.New("too many dispute files")
	ErrDisputeInvalidResolution = errors.New("invalid dispute resolution")
)

// TransferDispute es una fila de transfer_disputes. Las evidencias son claves del bucket privado; al mostrarlas se
// cambian por links firmados.
type TransferDispute struct {
	ID               string     `json:"id"`
	TransferID       string     `json:"transferId"`
	OpenedBy         string     `json:"openedBy"`
	Reason           string     `json:"reason"`
	BuyerEvidence    []string   `json:"buyerEvidence"`
	SellerReply      *string    `json:"sellerReply,omitempty"`
	SellerEvidence   []string   `json:"sellerEvidence"`
	SellerReplyDueAt *time.Time `json:"sellerReplyDueAt,omitempty"`
	Resolution       *string    `json:"resolution,omitempty"`
	ResolutionNote   *string    `json:"resolutionNote,omitempty"`
	ResolvedBy       *string    `json:"resolvedBy,omitempty"`
	ResolvedAt       *time.Time `json:"resolvedAt,omitempty"`
	CreatedAt        time.Time  `json:"createdAt"`
}

// Open: todavía no la resolvió un ADMIN.
func (d *TransferDispute) Open() bool { return d.ResolvedAt == nil }

// TransferDisputeCase es lo que ve el ADMIN en el panel: la disputa con su transferencia.
type TransferDisputeCase struct {
	Dispute  TransferDispute `json:"dispute"`
	Transfer Transfer        `json:"transfer"`
}

// TransferDisputeEvidencePrefix: carpeta privada de la evidencia de una transferencia.
func TransferDisputeEvidencePrefix(transferID string) string {
	return "transfers/disputes/" + transferID + "/"
}

// IsTransferDisputeEvidenceKey: la clave es de la evidencia de esa transferencia (y no de otra ni un link externo).
func IsTransferDisputeEvidenceKey(transferID, key string) bool {
	prefix := TransferDisputeEvidencePrefix(transferID)
	return strings.HasPrefix(key, prefix) && ticketKeyName.MatchString(strings.TrimPrefix(key, prefix))
}

// CleanDisputeText recorta espacios y valida el largo (min caracteres, hasta max).
func CleanDisputeText(text string, min, max int) (string, error) {
	text = strings.TrimSpace(text)
	n := utf8.RuneCountInString(text)
	if n < min || n > max {
		return "", ErrDisputeInvalidText
	}
	return text, nil
}

// CheckDisputeOpening: solo el comprador, con la entrada enviada y antes de que se complete sola.
func CheckDisputeOpening(t *Transfer, buyerID string, now time.Time) error {
	if t.BuyerID == nil || *t.BuyerID != buyerID {
		return ErrTransferForbidden
	}
	if t.Status != TransferStatusTicketSent {
		return ErrTransferInvalidTransition
	}
	if t.AutoCompleteAt != nil && !now.Before(*t.AutoCompleteAt) {
		return ErrDisputeWindowClosed
	}
	return nil
}

// CheckDisputeReply: solo el vendedor, una vez, con la disputa abierta y dentro del plazo.
func CheckDisputeReply(t *Transfer, d *TransferDispute, sellerID string, now time.Time) error {
	if t.SellerID != sellerID {
		return ErrTransferForbidden
	}
	if !d.Open() {
		return ErrDisputeAlreadyResolved
	}
	if d.SellerReply != nil {
		return ErrDisputeAlreadyReplied
	}
	if d.SellerReplyDueAt != nil && !now.Before(*d.SellerReplyDueAt) {
		return ErrDisputeReplyClosed
	}
	return nil
}

// ValidDisputeResolution: refund o release.
func ValidDisputeResolution(resolution string) bool {
	return resolution == DisputeResolutionRefund || resolution == DisputeResolutionRelease
}
