package secretbox

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func key(b byte) string {
	return base64.StdEncoding.EncodeToString([]byte(strings.Repeat(string(rune(b)), 32)))
}

func mustParse(t *testing.T, spec string) *Box {
	t.Helper()
	box, err := Parse(spec)
	if err != nil {
		t.Fatal(err)
	}
	return box
}

func TestRoundTrip(t *testing.T) {
	box := mustParse(t, "1:"+key('a'))
	sealed, err := box.Encrypt("APP_USR-token", "payment_accounts:x:access_token")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sealed, "APP_USR") || !strings.HasPrefix(sealed, "sb1.1.") {
		t.Fatalf("valor cifrado inesperado: %s", sealed)
	}
	got, err := box.Decrypt(sealed, "payment_accounts:x:access_token")
	if err != nil || got != "APP_USR-token" {
		t.Fatalf("got %q, %v", got, err)
	}
	again, _ := box.Encrypt("APP_USR-token", "payment_accounts:x:access_token")
	if again == sealed {
		t.Fatal("dos cifrados del mismo valor no deberían ser iguales (nonce aleatorio)")
	}
}

func TestDecryptFailsOutsideItsContext(t *testing.T) {
	box := mustParse(t, "1:"+key('a'))
	sealed, _ := box.Encrypt("secreto", "payment_accounts:x:access_token")
	for name, try := range map[string]func() (string, error){
		"otro campo": func() (string, error) { return box.Decrypt(sealed, "payment_accounts:x:refresh_token") },
		"otra fila":  func() (string, error) { return box.Decrypt(sealed, "payment_accounts:y:access_token") },
		"alterado": func() (string, error) {
			return box.Decrypt(sealed[:len(sealed)-2]+"AA", "payment_accounts:x:access_token")
		},
		"sin formato": func() (string, error) { return box.Decrypt("secreto", "payment_accounts:x:access_token") },
		"otra clave": func() (string, error) {
			return mustParse(t, "1:"+key('b')).Decrypt(sealed, "payment_accounts:x:access_token")
		},
		"id desconocido": func() (string, error) {
			return box.Decrypt(strings.Replace(sealed, "sb1.1.", "sb1.9.", 1), "payment_accounts:x:access_token")
		},
	} {
		if got, err := try(); !errors.Is(err, ErrDecrypt) || got != "" {
			t.Errorf("%s: got %q, %v", name, got, err)
		}
	}
}

func TestRotation(t *testing.T) {
	old := mustParse(t, "1:"+key('a'))
	sealed, _ := old.Encrypt("secreto", "ctx")

	rotated := mustParse(t, "2:"+key('b')+", 1:"+key('a'))
	if got, err := rotated.Decrypt(sealed, "ctx"); err != nil || got != "secreto" {
		t.Fatalf("la clave vieja tiene que seguir descifrando: %q, %v", got, err)
	}
	if !rotated.NeedsRotation(sealed) {
		t.Fatal("un valor con la clave vieja necesita recifrarse")
	}
	fresh, _ := rotated.Encrypt("secreto", "ctx")
	if !strings.HasPrefix(fresh, "sb1.2.") || rotated.NeedsRotation(fresh) {
		t.Fatalf("tiene que cifrar con la primera clave: %s", fresh)
	}
}

func TestParseRejectsBadKeys(t *testing.T) {
	for name, spec := range map[string]string{
		"vacío":      "",
		"sin id":     key('a'),
		"id vacío":   ":" + key('a'),
		"corta":      "1:" + base64.StdEncoding.EncodeToString([]byte("corta")),
		"no base64":  "1:%%%",
		"repetida":   "1:" + key('a') + ",1:" + key('b'),
		"id con dot": "a.b:" + key('a'),
		"solo comas": " , ",
	} {
		if _, err := Parse(spec); err == nil {
			t.Errorf("%s: se esperaba error", name)
		}
	}
	if _, err := Parse(""); !errors.Is(err, ErrNoKeys) {
		t.Errorf("sin claves: %v", err)
	}
}

func TestFromEnv(t *testing.T) {
	t.Setenv(EnvKeys, "")
	if _, err := FromEnv(); !errors.Is(err, ErrNoKeys) {
		t.Fatalf("sin variable: %v", err)
	}
	t.Setenv(EnvKeys, "1:"+key('a'))
	if _, err := FromEnv(); err != nil {
		t.Fatal(err)
	}
}
