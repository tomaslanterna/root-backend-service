package services

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

const (
	// paymentConnectStateTTL: tiempo para autorizar en Mercado Pago después de tocar "Conectar".
	paymentConnectStateTTL = 10 * time.Minute
	paymentConnectStateAAD = "payment_connect_state:" + domain.PaymentProviderMercadoPago
	// paymentTokenRefreshMargin: el token dura 180 días; se renueva cuando le quedan menos de 7.
	paymentTokenRefreshMargin = 7 * 24 * time.Hour
)

// paymentConnectState viaja en el state de OAuth, cifrado y autenticado (AES-GCM): nadie lo puede leer ni armar sin la
// clave. Lleva quién conecta (el callback llega sin sesión) y el code_verifier de PKCE, que así nunca se ve.
type paymentConnectState struct {
	UserID   string `json:"u"`
	Verifier string `json:"v"`
	Expires  int64  `json:"e"`
}

type paymentAccountService struct {
	repo     ports.PaymentAccountRepository
	provider ports.PaymentProvider
	sealer   ports.SecretSealer
	now      func() time.Time
}

var _ ports.PaymentAccountService = (*paymentAccountService)(nil)

func NewPaymentAccountService(repo ports.PaymentAccountRepository, provider ports.PaymentProvider, sealer ports.SecretSealer) ports.PaymentAccountService {
	return &paymentAccountService{repo: repo, provider: provider, sealer: sealer, now: time.Now}
}

// paymentTokenAAD ata cada token cifrado a su dueño y su campo: copiado a otra fila no se descifra.
func paymentTokenAAD(userID, provider, field string) string {
	return "payment_accounts:" + userID + ":" + provider + ":" + field
}

func (s *paymentAccountService) StartConnect(ctx context.Context, userID string) (string, error) {
	if userID == "" {
		return "", domain.ErrTransferForbidden
	}
	verifier, challenge, err := newPKCE()
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(paymentConnectState{UserID: userID, Verifier: verifier, Expires: s.now().Add(paymentConnectStateTTL).Unix()})
	if err != nil {
		return "", err
	}
	state, err := s.sealer.Encrypt(string(raw), paymentConnectStateAAD)
	if err != nil {
		return "", fmt.Errorf("sealing connect state: %w", err)
	}
	return s.provider.AuthorizeURL(state, challenge)
}

// newPKCE: verifier de 43 caracteres (32 bytes al azar) y challenge S256 = BASE64URL(SHA256(verifier)).
func newPKCE() (verifier, challenge string, err error) {
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return "", "", fmt.Errorf("generating PKCE verifier: %w", err)
	}
	verifier = base64.RawURLEncoding.EncodeToString(random)
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:]), nil
}

func (s *paymentAccountService) openState(state string) (*paymentConnectState, error) {
	raw, err := s.sealer.Decrypt(state, paymentConnectStateAAD)
	if err != nil {
		return nil, domain.ErrPaymentConnectInvalidState
	}
	var parsed paymentConnectState
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil || parsed.UserID == "" || parsed.Verifier == "" {
		return nil, domain.ErrPaymentConnectInvalidState
	}
	if s.now().Unix() > parsed.Expires {
		return nil, domain.ErrPaymentConnectInvalidState
	}
	return &parsed, nil
}

func (s *paymentAccountService) CompleteConnect(ctx context.Context, code, state string) error {
	parsed, err := s.openState(state)
	if err != nil {
		return err
	}
	tokens, err := s.provider.ExchangeCode(ctx, code, parsed.Verifier)
	if err != nil {
		return err
	}
	info, err := s.provider.GetAccountInfo(ctx, tokens.AccessToken)
	if err != nil {
		return err
	}
	if info.ID != tokens.ProviderUserID {
		return fmt.Errorf("payment account mismatch: token user %s, account %s", tokens.ProviderUserID, info.ID)
	}
	account := domain.PaymentAccount{
		UserID:         parsed.UserID,
		Provider:       domain.PaymentProviderMercadoPago,
		ProviderUserID: tokens.ProviderUserID,
		Country:        info.CountryID,
		LiveMode:       tokens.LiveMode,
	}
	if err := s.sealTokens(&account, tokens); err != nil {
		return err
	}
	_, err = s.repo.SaveConnected(ctx, account)
	return err
}

func (s *paymentAccountService) sealTokens(account *domain.PaymentAccount, tokens *ports.PaymentAccountTokens) error {
	accessEnc, err := s.sealer.Encrypt(tokens.AccessToken, paymentTokenAAD(account.UserID, account.Provider, "access_token"))
	if err != nil {
		return fmt.Errorf("sealing access token: %w", err)
	}
	account.AccessTokenEnc = accessEnc
	account.RefreshTokenEnc = nil
	if tokens.RefreshToken != "" {
		refreshEnc, err := s.sealer.Encrypt(tokens.RefreshToken, paymentTokenAAD(account.UserID, account.Provider, "refresh_token"))
		if err != nil {
			return fmt.Errorf("sealing refresh token: %w", err)
		}
		account.RefreshTokenEnc = &refreshEnc
	}
	account.ExpiresAt = nil
	if !tokens.ExpiresAt.IsZero() {
		expires := tokens.ExpiresAt
		account.ExpiresAt = &expires
	}
	return nil
}

func (s *paymentAccountService) Account(ctx context.Context, userID string) (domain.PaymentAccountView, error) {
	view := domain.PaymentAccountView{Provider: domain.PaymentProviderMercadoPago}
	account, err := s.repo.GetByUser(ctx, userID, domain.PaymentProviderMercadoPago)
	if errors.Is(err, domain.ErrPaymentAccountNotFound) {
		return view, nil
	}
	if err != nil {
		return view, err
	}
	view.Status = account.Status
	if account.Status == domain.PaymentAccountActive && !account.Usable(s.now()) {
		view.Status = domain.PaymentAccountExpired
	}
	if account.Status == domain.PaymentAccountRevoked {
		return view, nil
	}
	view.Connected = view.Status == domain.PaymentAccountActive
	view.Country = account.Country
	view.LiveMode = account.LiveMode
	view.ExpiresAt = account.ExpiresAt
	connectedAt := account.UpdatedAt
	view.ConnectedAt = &connectedAt
	return view, nil
}

func (s *paymentAccountService) Disconnect(ctx context.Context, userID string) error {
	account, err := s.repo.GetByUser(ctx, userID, domain.PaymentProviderMercadoPago)
	if errors.Is(err, domain.ErrPaymentAccountNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if account.Status == domain.PaymentAccountRevoked {
		return nil
	}
	open, err := s.repo.SellerHasOpenTransfers(ctx, userID)
	if err != nil {
		return err
	}
	if open {
		return domain.ErrPaymentAccountHasOpenTransfers
	}
	return s.repo.Revoke(ctx, account.ID)
}

func (s *paymentAccountService) SellerAccessToken(ctx context.Context, userID string) (string, string, error) {
	account, err := s.repo.GetByUser(ctx, userID, domain.PaymentProviderMercadoPago)
	if errors.Is(err, domain.ErrPaymentAccountNotFound) {
		return "", "", domain.ErrPaymentAccountReconnect
	}
	if err != nil {
		return "", "", err
	}
	if account.Status != domain.PaymentAccountActive {
		return "", "", domain.ErrPaymentAccountReconnect
	}
	if !s.needsRefresh(*account) {
		return s.accessToken(*account)
	}
	if account.RefreshTokenEnc == nil {
		if account.Usable(s.now()) {
			return s.accessToken(*account)
		}
		return "", "", domain.ErrPaymentAccountReconnect
	}

	refreshed, err := s.repo.UpdateLocked(ctx, account.ID, func(current domain.PaymentAccount) (*domain.PaymentAccount, error) {
		// Otro pedido ya la renovó (o la desconectaron) mientras esperábamos el bloqueo.
		if current.Status != domain.PaymentAccountActive || !s.needsRefresh(current) || current.RefreshTokenEnc == nil {
			return nil, nil
		}
		refreshToken, err := s.sealer.Decrypt(*current.RefreshTokenEnc, paymentTokenAAD(current.UserID, current.Provider, "refresh_token"))
		if err != nil {
			return nil, fmt.Errorf("opening refresh token: %w", err)
		}
		tokens, err := s.provider.RefreshToken(ctx, refreshToken)
		if errors.Is(err, ports.ErrPaymentProviderUnauthorized) {
			// El refresh token ya no sirve (revocado o vencido): hay que volver a conectar la cuenta.
			next := current
			next.Status = domain.PaymentAccountExpired
			return &next, nil
		}
		if err != nil {
			return nil, err
		}
		if tokens.ProviderUserID != "" && tokens.ProviderUserID != current.ProviderUserID {
			return nil, fmt.Errorf("refreshed token belongs to another payment account")
		}
		next := current
		next.Status = domain.PaymentAccountActive
		if err := s.sealTokens(&next, tokens); err != nil {
			return nil, err
		}
		return &next, nil
	})
	if err != nil {
		// Mercado Pago caído: si el token actual todavía sirve, se usa y se renueva en el próximo pedido.
		if account.Usable(s.now()) {
			log.Printf("payments: refreshing token of account %s failed, using the current one: %v", account.ID, err)
			return s.accessToken(*account)
		}
		return "", "", err
	}
	if refreshed.Status != domain.PaymentAccountActive || !refreshed.Usable(s.now()) {
		return "", "", domain.ErrPaymentAccountReconnect
	}
	return s.accessToken(*refreshed)
}

// ReportRejectedToken: Mercado Pago rechazó un token que para nosotros servía (el vendedor quitó el permiso desde su
// cuenta). Queda "expired" y el vendedor ve que tiene que volver a conectarla; no se insiste con ese token.
func (s *paymentAccountService) ReportRejectedToken(ctx context.Context, userID string) error {
	account, err := s.repo.GetByUser(ctx, userID, domain.PaymentProviderMercadoPago)
	if errors.Is(err, domain.ErrPaymentAccountNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = s.repo.UpdateLocked(ctx, account.ID, func(current domain.PaymentAccount) (*domain.PaymentAccount, error) {
		// Si mientras tanto la volvieron a conectar (otro token), no se toca.
		if current.Status != domain.PaymentAccountActive || current.AccessTokenEnc != account.AccessTokenEnc {
			return nil, nil
		}
		next := current
		next.Status = domain.PaymentAccountExpired
		return &next, nil
	})
	return err
}

func (s *paymentAccountService) needsRefresh(account domain.PaymentAccount) bool {
	return account.ExpiresAt != nil && !s.now().Add(paymentTokenRefreshMargin).Before(*account.ExpiresAt)
}

func (s *paymentAccountService) accessToken(account domain.PaymentAccount) (string, string, error) {
	token, err := s.sealer.Decrypt(account.AccessTokenEnc, paymentTokenAAD(account.UserID, account.Provider, "access_token"))
	if err != nil {
		return "", "", fmt.Errorf("opening access token: %w", err)
	}
	return token, account.ID, nil
}
