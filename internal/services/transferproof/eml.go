package transferproof

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"strings"

	"github.com/emersion/go-msgauth/dkim"
	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
	"golang.org/x/net/publicsuffix"

	"root-backend-service/internal/core/domain"
)

// Mail original de la compra (.eml): se acepta solo si tiene una firma DKIM válida del dominio que figura en From (o
// de un dominio padre) y ese dominio no es un correo personal. Así un mail reenviado, armado a mano o retocado no
// pasa: cambiar el cuerpo o los encabezados firmados rompe la firma.

// personalMailDomains son correos personales: un comprobante que "viene" de uno de estos es un reenvío o un mail
// armado. Se comparan con el dominio registrable del From (publicsuffix), o con el dominio entero.
var personalMailDomains = map[string]bool{
	"gmail.com": true, "googlemail.com": true, "icloud.com": true, "me.com": true, "mac.com": true,
	"proton.me": true, "protonmail.com": true, "protonmail.ch": true, "pm.me": true, "aol.com": true,
	"ymail.com": true, "msn.com": true, "tutanota.com": true, "tuta.io": true, "fastmail.com": true,
	"hey.com": true, "zohomail.com": true, "mail.ru": true, "web.de": true,
	// Uruguay
	"adinet.com.uy": true, "vera.com.uy": true, "montevideo.com.uy": true, "internet.com.uy": true,
	// Argentina
	"fibertel.com.ar": true, "speedy.com.ar": true, "arnet.com.ar": true,
}

// personalMailBrands son los correos personales con un dominio por país (hotmail.com, hotmail.es, yahoo.com.ar…):
// se compara la primera etiqueta del dominio registrable.
var personalMailBrands = map[string]bool{
	"hotmail": true, "outlook": true, "live": true, "yahoo": true, "gmx": true, "yandex": true,
}

// isPersonalMailDomain dice si el dominio es de un correo personal.
func isPersonalMailDomain(domainName string) bool {
	domainName = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domainName)), ".")
	if personalMailDomains[domainName] {
		return true
	}
	registrable, err := publicsuffix.EffectiveTLDPlusOne(domainName)
	if err != nil {
		return false
	}
	if personalMailDomains[registrable] {
		return true
	}
	brand, _, _ := strings.Cut(registrable, ".")
	return personalMailBrands[brand]
}

// domainWithin: d es el dominio o uno de sus padres ("mail.redtickets.uy" está dentro de "redtickets.uy").
func domainWithin(domainName, parent string) bool {
	domainName, parent = strings.ToLower(strings.TrimSuffix(domainName, ".")), strings.ToLower(strings.TrimSuffix(parent, "."))
	return parent != "" && (domainName == parent || strings.HasSuffix(domainName, "."+parent))
}

// looksLikeMail: se parsea como mail y tiene From. No mira la firma.
func looksLikeMail(data []byte) (*mail.Message, bool) {
	msg, err := mail.ReadMessage(bytes.NewReader(data))
	if err != nil || len(msg.Header["From"]) == 0 {
		return nil, false
	}
	return msg, true
}

// checkMail verifica la firma DKIM del mail y que el remitente sea una ticketera.
func (c *Checker) checkMail(ctx context.Context, data []byte, msg *mail.Message) error {
	if len(msg.Header["Dkim-Signature"]) == 0 {
		return domain.ProofUnverifiedMailError()
	}
	// Un segundo From agregado arriba se mostraría en lugar del firmado: con más de uno no se acepta.
	if len(msg.Header["From"]) != 1 {
		return domain.ProofUnverifiedMailError()
	}
	addrs, err := mail.ParseAddressList(msg.Header.Get("From"))
	if err != nil || len(addrs) != 1 {
		return domain.ProofUnverifiedMailError()
	}
	_, fromDomain, ok := strings.Cut(addrs[0].Address, "@")
	fromDomain = strings.ToLower(strings.TrimSpace(fromDomain))
	if !ok || fromDomain == "" {
		return domain.ProofUnverifiedMailError()
	}
	if isPersonalMailDomain(fromDomain) {
		return domain.ProofPersonalMailError()
	}
	if len(c.senderDomains) > 0 {
		allowed := false
		for _, d := range c.senderDomains {
			if domainWithin(fromDomain, d) {
				allowed = true
				break
			}
		}
		if !allowed {
			return domain.ProofSenderNotAllowedError()
		}
	}

	dnsCtx, cancel := context.WithTimeout(ctx, c.dnsTimeout)
	defer cancel()
	verifications, err := dkim.VerifyWithOptions(bytes.NewReader(data), &dkim.VerifyOptions{
		LookupTXT:        func(name string) ([]string, error) { return c.lookupTXT(dnsCtx, name) },
		MaxVerifications: 5,
	})
	if err != nil && !errors.Is(err, dkim.ErrTooManySignatures) {
		return domain.ProofUnverifiedMailError()
	}
	tempFailed := false
	for _, v := range verifications {
		if v == nil || !domainWithin(fromDomain, v.Domain) {
			continue
		}
		if v.Err == nil {
			return nil
		}
		if dkim.IsTempFail(v.Err) {
			tempFailed = true
		}
	}
	if tempFailed || dnsCtx.Err() != nil {
		// No es culpa del archivo: el DNS no respondió. Falla cerrado, pero como "probá de nuevo".
		return domain.ProofCheckUnavailableError()
	}
	return domain.ProofUnverifiedMailError()
}

// maxMailText: lo que se manda a Gemini del mail (texto, sin HTML).
const maxMailText = 60 << 10

// MailText arma el texto del mail para leer la compra: Asunto, De, Fecha y el cuerpo (text/plain y text/html sin
// etiquetas), sin adjuntos.
func MailText(data []byte) (string, error) {
	msg, err := mail.ReadMessage(bytes.NewReader(data))
	if err != nil {
		return "", fmt.Errorf("reading mail: %w", err)
	}
	decoder := mime.WordDecoder{CharsetReader: charset.NewReaderLabel}
	header := func(key string) string {
		raw := msg.Header.Get(key)
		if decoded, err := decoder.DecodeHeader(raw); err == nil {
			return decoded
		}
		return raw
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Asunto: %s\nDe: %s\nFecha: %s\n\n", header("Subject"), header("From"), header("Date"))
	collectMailText(&b, msg.Header, msg.Body, 0)
	text := b.String()
	if len(text) > maxMailText {
		text = text[:maxMailText]
	}
	return text, nil
}

// partHeader lo cumplen mail.Header y textproto.MIMEHeader.
type partHeader interface {
	Get(key string) string
}

func collectMailText(b *strings.Builder, header partHeader, body io.Reader, depth int) {
	if depth > 8 || b.Len() > maxMailText {
		return
	}
	mediaType, params, err := mime.ParseMediaType(header.Get("Content-Type"))
	if err != nil || mediaType == "" {
		mediaType, params = "text/plain", map[string]string{}
	}
	if strings.EqualFold(strings.TrimSpace(header.Get("Content-Disposition")), "attachment") ||
		strings.HasPrefix(strings.ToLower(header.Get("Content-Disposition")), "attachment;") {
		return
	}
	if strings.HasPrefix(mediaType, "multipart/") {
		reader := multipart.NewReader(body, params["boundary"])
		for {
			part, err := reader.NextRawPart()
			if err != nil {
				return
			}
			collectMailText(b, part.Header, part, depth+1)
		}
	}
	if mediaType != "text/plain" && mediaType != "text/html" {
		return
	}
	var decoded io.Reader = body
	switch strings.ToLower(strings.TrimSpace(header.Get("Content-Transfer-Encoding"))) {
	case "base64":
		decoded = base64.NewDecoder(base64.StdEncoding, body) // ignora los saltos de línea
	case "quoted-printable":
		decoded = quotedprintable.NewReader(body)
	}
	if cs := params["charset"]; cs != "" && !strings.EqualFold(cs, "utf-8") && !strings.EqualFold(cs, "us-ascii") {
		if r, err := charset.NewReaderLabel(cs, decoded); err == nil {
			decoded = r
		}
	}
	raw, err := io.ReadAll(io.LimitReader(decoded, 2*maxMailText))
	if err != nil && len(raw) == 0 {
		return
	}
	text := string(raw)
	if mediaType == "text/html" {
		text = htmlText(raw)
	}
	b.WriteString(strings.TrimSpace(text))
	b.WriteString("\n\n")
}

// htmlText saca el texto visible de un HTML (sin script ni style), un renglón por bloque.
func htmlText(raw []byte) string {
	z := html.NewTokenizer(bytes.NewReader(raw))
	var b strings.Builder
	skip := 0
	for {
		switch z.Next() {
		case html.ErrorToken:
			return collapseBlankLines(b.String())
		case html.StartTagToken:
			name, _ := z.TagName()
			switch string(name) {
			case "script", "style", "head":
				skip++
			case "br", "p", "div", "tr", "li", "h1", "h2", "h3", "h4", "table":
				b.WriteByte('\n')
			case "td", "th":
				b.WriteByte(' ')
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			switch string(name) {
			case "script", "style", "head":
				if skip > 0 {
					skip--
				}
			case "p", "div", "tr", "li", "h1", "h2", "h3", "h4", "table":
				b.WriteByte('\n')
			}
		case html.TextToken:
			if skip == 0 {
				if t := strings.Join(strings.Fields(string(z.Text())), " "); t != "" {
					b.WriteString(t)
					b.WriteByte(' ')
				}
			}
		}
	}
}

func collapseBlankLines(s string) string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if line = strings.Join(strings.Fields(line), " "); line != "" {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}
