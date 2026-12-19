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
}

// ConfigFromEnv lee TRANSFER_PROOF_SENDER_DOMAINS (dominios separados por coma; vacío acepta cualquier dominio que
// no sea un correo personal).
func ConfigFromEnv() Config {
	var cfg Config
	for _, item := range strings.Split(os.Getenv("TRANSFER_PROOF_SENDER_DOMAINS"), ",") {
		if item = strings.Trim(strings.ToLower(strings.TrimSpace(item)), "."); item != "" {
			cfg.SenderDomains = append(cfg.SenderDomains, item)
		}
	}
	return cfg
}

// Checker decide si un archivo es el comprobante original de la ticketera. Es seguro para uso concurrente.
type Checker struct {
	senderDomains []string
	lookupTXT     func(ctx context.Context, name string) ([]string, error)
	dnsTimeout    time.Duration
}

// NewChecker arma el revisor de autenticidad.
func NewChecker(cfg Config) *Checker {
	c := &Checker{senderDomains: cfg.SenderDomains, lookupTXT: cfg.LookupTXT, dnsTimeout: cfg.DNSTimeout}
	if c.lookupTXT == nil {
		c.lookupTXT = net.DefaultResolver.LookupTXT
	}
	if c.dnsTimeout <= 0 {
		c.dnsTimeout = DefaultDNSTimeout
	}
	return c
}

// Check devuelve el formato ("pdf" o "eml") y el Content-Type con el que se guarda, o un rechazo
// (*domain.TransferPublishError: proof_not_original, o proof_check_unavailable si el DNS no respondió). El tipo se
// decide por el contenido, nunca por el nombre ni el Content-Type que manda el cliente.
func (c *Checker) Check(ctx context.Context, data []byte) (format, contentType string, err error) {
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
