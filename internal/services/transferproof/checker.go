// Package transferproof revisa los comprobantes de compra de las transferencias de entradas: que el archivo sea el
// original de la ticketera (PDF sin editar o mail con firma DKIM) y, al publicar, que la compra coincida con la tanda
// elegida (lectura con Gemini; las reglas de la comparación están en domain.CheckProofReading).
package transferproof

import (
	"context"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"root-backend-service/internal/core/domain"
)

// DefaultDNSTimeout es lo máximo que se espera al DNS para buscar las claves DKIM.
const DefaultDNSTimeout = 5 * time.Second

// Config arma un Checker.
type Config struct {
	// SenderDomains: si no está vacía, el mail tiene que venir de uno de estos dominios (o un subdominio).
	SenderDomains []string
	// LookupTXT busca los TXT de DKIM. nil usa el DNS del sistema. Los tests ponen uno falso.
	LookupTXT func(ctx context.Context, name string) ([]string, error)
	// DNSTimeout: 0 usa DefaultDNSTimeout.
	DNSTimeout time.Duration
	// ScreenshotTicketeras: ticketeras que solo dan una captura; para estas se acepta una imagen sin verificar.
	ScreenshotTicketeras []string
}

// ConfigFromEnv lee TRANSFER_PROOF_SENDER_DOMAINS (dominios separados por coma; vacío acepta cualquier dominio que
// no sea un correo personal) y TRANSFER_PROOF_SCREENSHOT_TICKETERAS (vacío: domain.DefaultTransferScreenshotTicketeras).
func ConfigFromEnv() Config {
	cfg := Config{ScreenshotTicketeras: domain.TransferScreenshotTicketeras(os.Getenv("TRANSFER_PROOF_SCREENSHOT_TICKETERAS"))}
	for _, item := range strings.Split(os.Getenv("TRANSFER_PROOF_SENDER_DOMAINS"), ",") {
		if item = strings.Trim(strings.ToLower(strings.TrimSpace(item)), "."); item != "" {
			cfg.SenderDomains = append(cfg.SenderDomains, item)
		}
	}
	return cfg
}

// Checker decide si un archivo es el comprobante original de la ticketera. Es seguro para uso concurrente.
type Checker struct {
	senderDomains        []string
	screenshotTicketeras []string
	lookupTXT            func(ctx context.Context, name string) ([]string, error)
	dnsTimeout           time.Duration
}

// NewChecker arma el revisor de autenticidad.
func NewChecker(cfg Config) *Checker {
	c := &Checker{senderDomains: cfg.SenderDomains, screenshotTicketeras: cfg.ScreenshotTicketeras, lookupTXT: cfg.LookupTXT, dnsTimeout: cfg.DNSTimeout}
	if c.lookupTXT == nil {
		c.lookupTXT = net.DefaultResolver.LookupTXT
	}
	if c.dnsTimeout <= 0 {
		c.dnsTimeout = DefaultDNSTimeout
	}
	return c
}

// Check devuelve el formato ("pdf", "eml" o, para una ticketera que solo da captura, "jpg"/"png"/"webp") y el
// Content-Type con el que se guarda, o un rechazo (*domain.TransferPublishError: proof_not_original, o
// proof_check_unavailable si el DNS no respondió). El tipo se decide por el contenido, nunca por el nombre ni el
// Content-Type que manda el cliente. ticketera es el slug que eligió el vendedor (puede venir vacío).
func (c *Checker) Check(ctx context.Context, data []byte, ticketera string) (format, contentType string, err error) {
	if len(data) == 0 {
		return "", "", domain.ProofScreenshotError()
	}
	if isPDF(data) {
		if err := checkPDF(data); err != nil {
			return "", "", err
		}
		return domain.TransferProofPDF, "application/pdf", nil
	}
	if isImage(data) {
		// Entraste (y las de la lista) no dan comprobante: la captura se acepta sin verificar.
		if format, contentType, ok := screenshotFormat(data); ok && domain.AcceptsScreenshotProof(c.screenshotTicketeras, ticketera) {
			return format, contentType, nil
		}
		return "", "", domain.ProofScreenshotError()
	}
	if msg, ok := looksLikeMail(data); ok {
		if err := c.checkMail(ctx, data, msg); err != nil {
			return "", "", err
		}
		return domain.TransferProofEML, "message/rfc822", nil
	}
	return "", "", domain.ProofScreenshotError()
}

// screenshotFormat: las capturas que se guardan (la web las manda ya pasadas a JPEG).
func screenshotFormat(data []byte) (format, contentType string, ok bool) {
	contentType = http.DetectContentType(data)
	switch contentType {
	case "image/jpeg":
		return domain.TransferProofJPG, contentType, true
	case "image/png":
		return domain.TransferProofPNG, contentType, true
	case "image/webp":
		return domain.TransferProofWEBP, contentType, true
	}
	return "", "", false
}

// isImage: cualquier imagen (JPG, PNG, WebP, GIF, HEIC/HEIF de los iPhone).
func isImage(data []byte) bool {
	if strings.HasPrefix(http.DetectContentType(data), "image/") {
		return true
	}
	// HEIC/HEIF/AVIF: caja "ftyp" con su marca en los bytes 4..12.
	if len(data) >= 12 && string(data[4:8]) == "ftyp" {
		switch string(data[8:12]) {
		case "heic", "heix", "hevc", "hevx", "heim", "heis", "mif1", "msf1", "avif":
			return true
		}
	}
	return false
}
