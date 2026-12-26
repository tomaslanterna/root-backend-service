package domain

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxBioLength es el largo máximo de la bio, en caracteres (también en el CHECK de la migración 00021 y en
	// src/lib/bio.ts de la web: si cambia uno, cambiar los otros).
	MaxBioLength = 150
	// maxBioLines evita que una bio de puros saltos de línea empuje el resto del perfil.
	maxBioLines = 5
)

// ErrBioTooLong: la bio pasa de MaxBioLength caracteres.
var ErrBioTooLong = errors.New("bio is too long")

// NormalizeBio limpia la bio: saca caracteres de control y de dirección de texto (dan vuelta lo que sigue en la
// pantalla), espacios de más y renglones vacíos; del quinto renglón en adelante sigue todo en el mismo. Una bio vacía
// es válida: la borra.
func NormalizeBio(raw string) (string, error) {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	clean := strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case unicode.IsControl(r):
			return ' '
		case r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069:
			return -1
		}
		return r
	}, raw)

	lines := make([]string, 0, maxBioLines)
	for _, line := range strings.Split(clean, "\n") {
		line = strings.Join(strings.Fields(line), " ")
		switch {
		case line == "":
		case len(lines) == maxBioLines:
			lines[maxBioLines-1] += " " + line
		default:
			lines = append(lines, line)
		}
	}
	bio := strings.Join(lines, "\n")
	if utf8.RuneCountInString(bio) > MaxBioLength {
		return "", ErrBioTooLong
	}
	return bio, nil
}
