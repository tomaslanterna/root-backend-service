// Package secretbox cifra secretos que se guardan en la base, como los tokens de Mercado Pago de los vendedores
// (payment_accounts). Usa AES-256-GCM con claves que viven fuera de la base (variable de entorno en el EC2).
//
// Las claves van en PAYMENT_TOKENS_KEYS, separadas por coma, cada una como "<id>:<32 bytes en base64>":
//
//	PAYMENT_TOKENS_KEYS="2:<nueva>,1:<vieja>"
//
// La primera cifra; todas descifran. Para rotar: agregar la nueva adelante, recifrar lo guardado y después sacar la
// vieja. Generar una clave: `openssl rand -base64 32`.
//
// El texto cifrado es "sb1.<id>.<base64url(nonce|cifrado)>". Cada valor se cifra atado a su contexto (aad, por
// ejemplo "payment_accounts:<id>:access_token"): copiar un valor cifrado a otra fila o a otro campo no lo descifra.
package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
)

// EnvKeys es la variable de entorno con las claves.
const EnvKeys = "PAYMENT_TOKENS_KEYS"

const prefix = "sb1"

var (
	// ErrNoKeys: no hay claves configuradas.
	ErrNoKeys = errors.New("secretbox: no keys configured")
	// ErrDecrypt: el valor no se pudo descifrar (clave desconocida, contexto distinto o valor alterado).
	ErrDecrypt = errors.New("secretbox: cannot decrypt value")
)

// Box cifra con la clave actual y descifra con cualquiera de las configuradas.
type Box struct {
	currentID string
	aeads     map[string]cipher.AEAD
}

// FromEnv arma el Box con PAYMENT_TOKENS_KEYS.
func FromEnv() (*Box, error) {
	return Parse(os.Getenv(EnvKeys))
}

// Parse arma el Box a partir de "<id>:<base64>,<id>:<base64>". La primera clave es la que cifra.
func Parse(spec string) (*Box, error) {
	box := &Box{aeads: map[string]cipher.AEAD{}}
	for _, entry := range strings.Split(spec, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		id, encoded, ok := strings.Cut(entry, ":")
		id = strings.TrimSpace(id)
		if !ok || id == "" || strings.ContainsAny(id, ". ") {
			return nil, fmt.Errorf("secretbox: each key must be <id>:<base64>")
		}
		if _, dup := box.aeads[id]; dup {
			return nil, fmt.Errorf("secretbox: key id %q is repeated", id)
		}
		key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
		if err != nil {
			return nil, fmt.Errorf("secretbox: key %q is not valid base64", id)
		}
		if len(key) != 32 {
			return nil, fmt.Errorf("secretbox: key %q must be 32 bytes, got %d", id, len(key))
		}
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, err
		}
		aead, err := cipher.NewGCM(block)
		if err != nil {
			return nil, err
		}
		box.aeads[id] = aead
		if box.currentID == "" {
			box.currentID = id
		}
	}
	if box.currentID == "" {
		return nil, ErrNoKeys
	}
	return box, nil
}

// Encrypt cifra plaintext atado a aad con la clave actual.
func (b *Box) Encrypt(plaintext, aad string) (string, error) {
	aead := b.aeads[b.currentID]
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("secretbox: reading nonce: %w", err)
	}
	sealed := aead.Seal(nonce, nonce, []byte(plaintext), []byte(aad))
	return prefix + "." + b.currentID + "." + base64.RawURLEncoding.EncodeToString(sealed), nil
}

// Decrypt descifra un valor de Encrypt con el mismo aad.
func (b *Box) Decrypt(ciphertext, aad string) (string, error) {
	parts := strings.SplitN(ciphertext, ".", 3)
	if len(parts) != 3 || parts[0] != prefix {
		return "", ErrDecrypt
	}
	aead, ok := b.aeads[parts[1]]
	if !ok {
		return "", ErrDecrypt
	}
	sealed, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sealed) < aead.NonceSize()+aead.Overhead() {
		return "", ErrDecrypt
	}
	nonce, body := sealed[:aead.NonceSize()], sealed[aead.NonceSize():]
	plain, err := aead.Open(nil, nonce, body, []byte(aad))
	if err != nil {
		return "", ErrDecrypt
	}
	return string(plain), nil
}

// NeedsRotation dice si un valor está cifrado con una clave que no es la actual (para recifrarlo).
func (b *Box) NeedsRotation(ciphertext string) bool {
	parts := strings.SplitN(ciphertext, ".", 3)
	return len(parts) != 3 || parts[1] != b.currentID
}
