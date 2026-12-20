package transferproof

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/emersion/go-msgauth/dkim"

	"root-backend-service/internal/core/domain"
)

// Mails firmados con una clave generada en el test y un DNS falso que publica su clave pública.

var (
	testKeyOnce sync.Once
	testKey     *rsa.PrivateKey
)

func dkimKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	testKeyOnce.Do(func() {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
		testKey = key
	})
	return testKey
}

// fakeDNS publica la clave en <selector>._domainkey.<dominio> para los dominios dados.
func fakeDNS(t *testing.T, domains ...string) func(context.Context, string) ([]string, error) {
	t.Helper()
	pub, err := x509.MarshalPKIXPublicKey(&dkimKey(t).PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	record := "v=DKIM1; k=rsa; p=" + base64.StdEncoding.EncodeToString(pub)
	return func(_ context.Context, name string) ([]string, error) {
		for _, d := range domains {
			if name == "s1._domainkey."+d {
				return []string{record}, nil
			}
		}
		return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
	}
}

func rawMail(from, body string) string {
	return "From: " + from + "\r\n" +
		"To: comprador@example.org\r\n" +
		"Subject: =?UTF-8?Q?Tu_compra_est=C3=A1_confirmada?=\r\n" +
		"Date: Fri, 18 Dec 2026 20:00:00 -0300\r\n" +
		"Message-ID: <abc@tickets.example.uy>\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"\r\n" + body
}

func signMail(t *testing.T, raw, signingDomain string) []byte {
	t.Helper()
	var out bytes.Buffer
	err := dkim.Sign(&out, strings.NewReader(raw), &dkim.SignOptions{
		Domain: signingDomain, Selector: "s1", Signer: dkimKey(t),
		HeaderCanonicalization: dkim.CanonicalizationRelaxed, BodyCanonicalization: dkim.CanonicalizationRelaxed,
		HeaderKeys: []string{"From", "To", "Subject", "Date", "Message-ID"},
	})
	if err != nil {
		t.Fatalf("firmando: %v", err)
	}
	return out.Bytes()
}

const mailBody = "Fiesta de fin de año - General Tanda 2 - 1 entrada - $U 1.500\r\nOrden 12345\r\n"

func TestCheckerMail(t *testing.T) {
	cases := []struct {
		name    string
		data    func(t *testing.T) []byte
		dns     []string
		senders []string
		lookup  func(context.Context, string) ([]string, error)
		code    string
	}{
		{name: "firma válida del mismo dominio", dns: []string{"tickets.example.uy"},
			data: func(t *testing.T) []byte {
				return signMail(t, rawMail("Ventas <ventas@tickets.example.uy>", mailBody), "tickets.example.uy")
			}},
		{name: "firma del dominio padre (alineación relajada)", dns: []string{"example.uy"},
			data: func(t *testing.T) []byte {
				return signMail(t, rawMail("ventas@mail.example.uy", mailBody), "example.uy")
			}},
		{name: "firma de otro dominio", dns: []string{"otro.example.com"},
			data: func(t *testing.T) []byte {
				return signMail(t, rawMail("ventas@tickets.example.uy", mailBody), "otro.example.com")
			}, code: domain.PublishErrProofNotOriginal},
		{name: "firma de un subdominio del From", dns: []string{"mkt.tickets.example.uy"},
			data: func(t *testing.T) []byte {
				return signMail(t, rawMail("ventas@tickets.example.uy", mailBody), "mkt.tickets.example.uy")
			}, code: domain.PublishErrProofNotOriginal},
		{name: "cuerpo editado", dns: []string{"tickets.example.uy"},
			data: func(t *testing.T) []byte {
				signed := signMail(t, rawMail("ventas@tickets.example.uy", mailBody), "tickets.example.uy")
				return bytes.Replace(signed, []byte("1.500"), []byte("3.000"), 1)
			}, code: domain.PublishErrProofNotOriginal},
		{name: "asunto editado", dns: []string{"tickets.example.uy"},
			data: func(t *testing.T) []byte {
				signed := signMail(t, rawMail("ventas@tickets.example.uy", mailBody), "tickets.example.uy")
				return bytes.Replace(signed, []byte("Tu_compra"), []byte("Su_compra"), 1)
			}, code: domain.PublishErrProofNotOriginal},
		{name: "sin firma", dns: []string{"tickets.example.uy"},
			data: func(t *testing.T) []byte { return []byte(rawMail("ventas@tickets.example.uy", mailBody)) },
			code: domain.PublishErrProofNotOriginal},
		{name: "clave que no está en el DNS", dns: nil,
			data: func(t *testing.T) []byte {
				return signMail(t, rawMail("ventas@tickets.example.uy", mailBody), "tickets.example.uy")
			}, code: domain.PublishErrProofNotOriginal},
		{name: "gmail firmado por gmail", dns: []string{"gmail.com"},
			data: func(t *testing.T) []byte {
				return signMail(t, rawMail("alguien@gmail.com", mailBody), "gmail.com")
			}, code: domain.PublishErrProofNotOriginal},
		{name: "hotmail de otro país", dns: []string{"hotmail.com.ar"},
			data: func(t *testing.T) []byte {
				return signMail(t, rawMail("alguien@hotmail.com.ar", mailBody), "hotmail.com.ar")
			}, code: domain.PublishErrProofNotOriginal},
		{name: "adinet", dns: []string{"adinet.com.uy"},
			data: func(t *testing.T) []byte {
				return signMail(t, rawMail("alguien@adinet.com.uy", mailBody), "adinet.com.uy")
			}, code: domain.PublishErrProofNotOriginal},
		{name: "remitente en la lista", dns: []string{"tickets.example.uy"}, senders: []string{"example.uy"},
			data: func(t *testing.T) []byte {
				return signMail(t, rawMail("ventas@tickets.example.uy", mailBody), "tickets.example.uy")
			}},
		{name: "remitente fuera de la lista", dns: []string{"tickets.example.uy"}, senders: []string{"redtickets.uy"},
			data: func(t *testing.T) []byte {
				return signMail(t, rawMail("ventas@tickets.example.uy", mailBody), "tickets.example.uy")
			}, code: domain.PublishErrProofNotOriginal},
		{name: "dos From", dns: []string{"tickets.example.uy"},
			data: func(t *testing.T) []byte {
				signed := signMail(t, rawMail("ventas@tickets.example.uy", mailBody), "tickets.example.uy")
				return append([]byte("From: ventas@otra.example.uy\r\n"), signed...)
			}, code: domain.PublishErrProofNotOriginal},
		{name: "DNS caído", lookup: func(context.Context, string) ([]string, error) {
			return nil, &net.DNSError{Err: "timeout", Name: "x", IsTimeout: true, IsTemporary: true}
		}, data: func(t *testing.T) []byte {
			return signMail(t, rawMail("ventas@tickets.example.uy", mailBody), "tickets.example.uy")
		}, code: domain.PublishErrProofCheckUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lookup := tc.lookup
			if lookup == nil {
				lookup = fakeDNS(t, tc.dns...)
			}
			checker := NewChecker(Config{SenderDomains: tc.senders, LookupTXT: lookup})
			format, contentType, err := checker.Check(context.Background(), tc.data(t), "")
			if got := domain.PublishErrorCode(err); got != tc.code {
				t.Fatalf("código = %q, se esperaba %q (err %v)", got, tc.code, err)
			}
			if tc.code == "" && (format != domain.TransferProofEML || contentType != "message/rfc822") {
				t.Fatalf("formato = %q, tipo = %q", format, contentType)
			}
		})
	}
}

func TestCheckerMailDNSUsesRequestContextWithTimeout(t *testing.T) {
	var hadDeadline bool
	lookup := fakeDNS(t, "tickets.example.uy")
	checker := NewChecker(Config{LookupTXT: func(ctx context.Context, name string) ([]string, error) {
		_, hadDeadline = ctx.Deadline()
		return lookup(ctx, name)
	}})
	if _, _, err := checker.Check(context.Background(), signMail(t, rawMail("ventas@tickets.example.uy", mailBody), "tickets.example.uy"), ""); err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !hadDeadline {
		t.Fatal("la búsqueda DNS tiene que tener timeout")
	}
}

func TestIsPersonalMailDomain(t *testing.T) {
	for d, want := range map[string]bool{
		"gmail.com": true, "GMail.com": true, "outlook.es": true, "live.com.ar": true, "yahoo.com": true, "icloud.com": true,
		"proton.me": true, "gmx.de": true, "adinet.com.uy": true,
		"redtickets.com.uy": false, "tickantel.com.uy": false, "live.passline.com": false, "mail.example.uy": false,
	} {
		if got := isPersonalMailDomain(d); got != want {
			t.Errorf("%s: %v, se esperaba %v", d, got, want)
		}
	}
}

func TestConfigFromEnv(t *testing.T) {
	t.Setenv("TRANSFER_PROOF_SENDER_DOMAINS", " RedTickets.com.uy, .tickantel.com.uy ,,")
	cfg := ConfigFromEnv()
	if len(cfg.SenderDomains) != 2 || cfg.SenderDomains[0] != "redtickets.com.uy" || cfg.SenderDomains[1] != "tickantel.com.uy" {
		t.Fatalf("dominios = %q", cfg.SenderDomains)
	}
	t.Setenv("TRANSFER_PROOF_SENDER_DOMAINS", "")
	if cfg := ConfigFromEnv(); cfg.SenderDomains != nil {
		t.Fatalf("vacío tenía que aceptar cualquier dominio: %q", cfg.SenderDomains)
	}

	t.Setenv("TRANSFER_PROOF_SCREENSHOT_TICKETERAS", "")
	if cfg := ConfigFromEnv(); len(cfg.ScreenshotTicketeras) != 1 || cfg.ScreenshotTicketeras[0] != "entraste" {
		t.Fatalf("por defecto solo entraste: %q", cfg.ScreenshotTicketeras)
	}
	t.Setenv("TRANSFER_PROOF_SCREENSHOT_TICKETERAS", " Entraste, Otra ")
	if cfg := ConfigFromEnv(); len(cfg.ScreenshotTicketeras) != 2 || cfg.ScreenshotTicketeras[1] != "otra" {
		t.Fatalf("lista = %q", cfg.ScreenshotTicketeras)
	}
}

func TestMailText(t *testing.T) {
	raw := "From: =?UTF-8?Q?Ticketer=C3=ADa?= <ventas@tickets.example.uy>\r\n" +
		"Subject: =?UTF-8?Q?Confirmaci=C3=B3n?=\r\n" +
		"Date: Fri, 18 Dec 2026 20:00:00 -0300\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=\"out\"\r\n\r\n" +
		"--out\r\n" +
		"Content-Type: multipart/alternative; boundary=\"alt\"\r\n\r\n" +
		"--alt\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"Content-Transfer-Encoding: quoted-printable\r\n\r\n" +
		"Tanda 2 =E2=80=94 $U 1.500\r\n" +
		"--alt\r\n" +
		"Content-Type: text/html; charset=utf-8\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\n" +
		base64.StdEncoding.EncodeToString([]byte("<html><head><style>p{}</style></head><body><p>Evento: <b>Fiesta</b></p><script>x()</script><table><tr><td>Orden</td><td>123</td></tr></table></body></html>")) + "\r\n" +
		"--alt--\r\n" +
		"--out\r\n" +
		"Content-Type: application/pdf\r\n" +
		"Content-Disposition: attachment; filename=\"e.pdf\"\r\n\r\n" +
		"%PDF-1.4 binario\r\n" +
		"--out--\r\n"
	text, err := MailText([]byte(raw))
	if err != nil {
		t.Fatalf("MailText: %v", err)
	}
	for _, want := range []string{"Asunto: Confirmación", "Ticketería", "Fecha: Fri, 18 Dec 2026", "Tanda 2 — $U 1.500", "Evento: Fiesta", "Orden 123"} {
		if !strings.Contains(text, want) {
			t.Errorf("falta %q en:\n%s", want, text)
		}
	}
	for _, unwanted := range []string{"x()", "p{}", "%PDF", "<b>"} {
		if strings.Contains(text, unwanted) {
			t.Errorf("no tenía que estar %q en:\n%s", unwanted, text)
		}
	}
}

func TestMailTextRejectsNonMail(t *testing.T) {
	if _, err := MailText([]byte("no es un mail")); err == nil {
		t.Fatal("tenía que fallar")
	}
	if !errors.Is(domain.ProofUnverifiedMailError(), domain.ErrTransferInvalidInput) {
		t.Fatal("los rechazos tienen que ser TransferPublishError")
	}
}
