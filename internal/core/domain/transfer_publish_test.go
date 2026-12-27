package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

const (
	publishSeller = "seller-1"
	publishEvent  = "aaaaaaaa-0000-0000-0000-000000000001"
	publishProof  = "transfers/proofs/seller-1/0b5c1a3e-7f0e-4a51-9d0c-3f5b2a1c9e77.pdf"
)

func validPublishInput() PublishTransferInput {
	return PublishTransferInput{
		EventID:        publishEvent,
		TicketTierName: "General",
		Price:          1200,
		Ticketera:      "redtickets",
		DeliveryMethod: TransferDeliveryNominal,
		ProofFileKey:   publishProof,
	}
}

func TestNormalizePublishInput(t *testing.T) {
	rules := DefaultTransferPublishRules()
	cases := []struct {
		name   string
		mutate func(*PublishTransferInput)
		rules  *TransferPublishRules
		code   string
	}{
		{name: "válido", mutate: func(*PublishTransferInput) {}},
		{name: "limpia espacios y mayúsculas", mutate: func(in *PublishTransferInput) {
			in.Ticketera, in.DeliveryMethod, in.ProofFileKey = " RedTickets ", "FILE", "/"+publishProof
		}},
		{name: "evento que no es uuid", mutate: func(in *PublishTransferInput) { in.EventID = "fiesta" }, code: PublishErrInvalidRequest},
		{name: "sin tanda", mutate: func(in *PublishTransferInput) { in.TicketTierName = "  " }, code: PublishErrInvalidRequest},
		{name: "precio cero", mutate: func(in *PublishTransferInput) { in.Price = 0 }, code: PublishErrInvalidRequest},
		{name: "precio negativo", mutate: func(in *PublishTransferInput) { in.Price = -5 }, code: PublishErrInvalidRequest},
		{name: "entrega desconocida", mutate: func(in *PublishTransferInput) { in.DeliveryMethod = "email" }, code: PublishErrInvalidRequest},
		{name: "ticketera con espacios", mutate: func(in *PublishTransferInput) { in.Ticketera = "red tickets" }, code: PublishErrInvalidRequest},
		{name: "ticketera fuera de la lista", mutate: func(in *PublishTransferInput) { in.Ticketera = "passline" },
			rules: &TransferPublishRules{Ticketeras: []string{"redtickets", "tickantel"}}, code: PublishErrTicketeraUnsupported},
		{name: "ticketera de la lista", mutate: func(in *PublishTransferInput) { in.Ticketera = "Tickantel" },
			rules: &TransferPublishRules{Ticketeras: []string{"redtickets", "tickantel"}}},
		{name: "sin comprobante", mutate: func(in *PublishTransferInput) { in.ProofFileKey = "" }, code: PublishErrProofRequired},
		{name: "comprobante de otra persona", mutate: func(in *PublishTransferInput) {
			in.ProofFileKey = "transfers/proofs/otro/0b5c1a3e-7f0e-4a51-9d0c-3f5b2a1c9e77.pdf"
		}, code: PublishErrProofRequired},
		{name: "comprobante con ruta rara", mutate: func(in *PublishTransferInput) {
			in.ProofFileKey = "transfers/proofs/seller-1/../kyc/x/face.jpg"
		}, code: PublishErrProofRequired},
		{name: "comprobante fuera de la carpeta", mutate: func(in *PublishTransferInput) { in.ProofFileKey = "kyc/abc/face.jpg" }, code: PublishErrProofRequired},
		{name: "comprobante en mail", mutate: func(in *PublishTransferInput) {
			in.ProofFileKey = "transfers/proofs/seller-1/0b5c1a3e-7f0e-4a51-9d0c-3f5b2a1c9e77.eml"
		}},
		{name: "captura de una ticketera que da comprobante", mutate: func(in *PublishTransferInput) {
			in.ProofFileKey = "transfers/proofs/seller-1/0b5c1a3e-7f0e-4a51-9d0c-3f5b2a1c9e77.jpg"
		}, code: PublishErrProofNotOriginal},
		{name: "captura de Entraste", mutate: func(in *PublishTransferInput) {
			in.Ticketera, in.ProofFileKey = "Entraste", "transfers/proofs/seller-1/0b5c1a3e-7f0e-4a51-9d0c-3f5b2a1c9e77.jpg"
		}},
		{name: "captura de Entraste sin lista de capturas", mutate: func(in *PublishTransferInput) {
			in.Ticketera, in.ProofFileKey = "entraste", "transfers/proofs/seller-1/0b5c1a3e-7f0e-4a51-9d0c-3f5b2a1c9e77.png"
		}, rules: &TransferPublishRules{}, code: PublishErrProofNotOriginal},
		{name: "gif", mutate: func(in *PublishTransferInput) {
			in.Ticketera, in.ProofFileKey = "entraste", "transfers/proofs/seller-1/0b5c1a3e-7f0e-4a51-9d0c-3f5b2a1c9e77.gif"
		}, code: PublishErrProofRequired},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := validPublishInput()
			tc.mutate(&in)
			r := rules
			if tc.rules != nil {
				r = *tc.rules
			}
			out, err := NormalizePublishInput(in, publishSeller, r)
			if got := PublishErrorCode(err); got != tc.code {
				t.Fatalf("código = %q, se esperaba %q (err %v)", got, tc.code, err)
			}
			if tc.code == "" && (out.Ticketera != strings.ToLower(out.Ticketera) || out.ProofFileKey[0] == '/') {
				t.Fatalf("no normalizó: %+v", out)
			}
			if tc.code != "" && !errors.Is(err, ErrTransferInvalidInput) {
				t.Fatalf("el rechazo tiene que seguir siendo ErrTransferInvalidInput: %v", err)
			}
		})
	}
}

func TestNormalizePublishInputRoundsPrice(t *testing.T) {
	in := validPublishInput()
	in.Price = 1199.999
	out, err := NormalizePublishInput(in, publishSeller, DefaultTransferPublishRules())
	if err != nil || out.Price != 1200 {
		t.Fatalf("precio = %v, err = %v", out.Price, err)
	}
}

func TestCheckPublishEvent(t *testing.T) {
	now := time.Date(2026, 12, 18, 20, 0, 0, 0, time.UTC)
	ar, uy := CountryArgentina, "uy"
	base := func() *Event {
		return &Event{
			ID:   publishEvent,
			Date: now.Add(48 * time.Hour),
			TicketTiers: []TicketTier{
				{Name: "General", Price: price(1500), Currency: "UYU"},
				{Name: "VIP", Price: price(80), Currency: "USD", SoldOut: true},
				{Name: "Pesos sin moneda", Price: price(900)},
				{Name: "Con signo", Price: price(700), Currency: "$"},
				{Name: "Venti", Price: price(30000), Currency: "ARS"},
				{Name: "Canje Santander", Price: nil},
				{Name: "Cortesía", Price: price(0)},
			},
		}
	}
	cases := []struct {
		name      string
		mutate    func(*Event, *PublishTransferInput)
		code      string
		currency  string
		faceValue float64
	}{
		{name: "pesos uruguayos", mutate: func(*Event, *PublishTransferInput) {}, currency: "UYU", faceValue: 1500},
		{name: "precio igual al de la tanda", mutate: func(_ *Event, in *PublishTransferInput) { in.Price = 1500 }, currency: "UYU", faceValue: 1500},
		{name: "tanda agotada en dólares", mutate: func(_ *Event, in *PublishTransferInput) { in.TicketTierName, in.Price = "vip", 80 }, currency: "USD", faceValue: 80},
		{name: "tanda sin moneda en Uruguay", mutate: func(_ *Event, in *PublishTransferInput) { in.TicketTierName, in.Price = "Pesos sin moneda", 900 }, currency: "UYU", faceValue: 900},
		{name: "tanda con \"$\" en Uruguay", mutate: func(_ *Event, in *PublishTransferInput) { in.TicketTierName, in.Price = "Con signo", 650 }, currency: "UYU", faceValue: 700},
		{name: "país en minúsculas", mutate: func(e *Event, _ *PublishTransferInput) { e.Country = &uy }, currency: "UYU", faceValue: 1500},
		{name: "evento inexistente", mutate: nil, code: PublishErrEventNotFound},
		{name: "evento ya empezado", mutate: func(e *Event, _ *PublishTransferInput) { e.Date = now.Add(-3 * time.Hour) }, code: PublishErrEventStarted},
		{name: "evento en Argentina", mutate: func(e *Event, _ *PublishTransferInput) { e.Country = &ar }, code: PublishErrEventCountry},
		{name: "tanda que no existe", mutate: func(_ *Event, in *PublishTransferInput) { in.TicketTierName = "Platea" }, code: PublishErrTierNotFound},
		{name: "cortesía", mutate: func(_ *Event, in *PublishTransferInput) { in.TicketTierName = "Cortesía" }, code: PublishErrTierNotFound},
		{name: "canje sin precio", mutate: func(_ *Event, in *PublishTransferInput) { in.TicketTierName = "Canje Santander" }, code: PublishErrTierWithoutPrice},
		{name: "pesos argentinos", mutate: func(_ *Event, in *PublishTransferInput) { in.TicketTierName, in.Price = "Venti", 100 }, code: PublishErrCurrencyUnsupported},
		{name: "más caro que la tanda", mutate: func(_ *Event, in *PublishTransferInput) { in.Price = 1500.01 }, code: PublishErrPriceAboveFaceValue},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			event := base()
			in := validPublishInput()
			if tc.mutate == nil {
				event = nil
			} else {
				tc.mutate(event, &in)
			}
			ticket, err := CheckPublishEvent(event, in, now)
			if got := PublishErrorCode(err); got != tc.code {
				t.Fatalf("código = %q, se esperaba %q (err %v)", got, tc.code, err)
			}
			if tc.code == "" && (ticket.Currency != tc.currency || ticket.FaceValue != tc.faceValue || ticket.TierName == "") {
				t.Fatalf("entrada = %+v", ticket)
			}
		})
	}
}

func TestCheckPublishAccount(t *testing.T) {
	cases := []struct {
		name    string
		account *PaymentAccount
		code    string
	}{
		{name: "activa de Uruguay", account: &PaymentAccount{Status: PaymentAccountActive, Country: "UY"}},
		{name: "país en minúsculas", account: &PaymentAccount{Status: PaymentAccountActive, Country: "uy"}},
		{name: "sin cuenta", account: nil, code: PublishErrPaymentAccount},
		{name: "desconectada", account: &PaymentAccount{Status: PaymentAccountRevoked, Country: "UY"}, code: PublishErrPaymentAccount},
		{name: "vencida", account: &PaymentAccount{Status: PaymentAccountExpired, Country: "UY"}, code: PublishErrPaymentReconnect},
		{name: "de Argentina", account: &PaymentAccount{Status: PaymentAccountActive, Country: "AR"}, code: PublishErrPaymentCountry},
		{name: "sin país", account: &PaymentAccount{Status: PaymentAccountActive}, code: PublishErrPaymentCountry},
	}
	for _, tc := range cases {
		if got := PublishErrorCode(CheckPublishAccount(tc.account)); got != tc.code {
			t.Errorf("%s: código = %q, se esperaba %q", tc.name, got, tc.code)
		}
	}
}

func TestTransferServiceFee(t *testing.T) {
	cases := []struct{ price, percent, want float64 }{
		{1000, 15, 150},
		{1234, 15, 185.1},
		{99.99, 15, 15},
		{80, 12.5, 10},
		{1000, 0, 0},
		{0, 15, 0},
	}
	for _, tc := range cases {
		if got := TransferServiceFee(tc.price, tc.percent); got != tc.want {
			t.Errorf("TransferServiceFee(%v, %v) = %v, se esperaba %v", tc.price, tc.percent, got, tc.want)
		}
	}
}

func TestPublishLimitErrorCode(t *testing.T) {
	if PublishErrorCode(PublishLimitError()) != PublishErrLimitReached || PublishErrorCode(errors.New("x")) != "" {
		t.Fatal("códigos inesperados")
	}
}

func TestClosedTransferStatusesMatchTransferIsClosed(t *testing.T) {
	closed := map[TransferStatus]bool{}
	for _, status := range ClosedTransferStatuses {
		closed[status] = true
	}
	all := append([]TransferStatus{TransferStatusAvailable}, OpenTransferStatuses...)
	all = append(all, ClosedTransferStatuses...)
	for _, status := range all {
		if TransferIsClosed(status) != closed[status] {
			t.Errorf("%s: TransferIsClosed = %v, en la lista = %v", status, TransferIsClosed(status), closed[status])
		}
	}
}
