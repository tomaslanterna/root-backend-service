package domain

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Muro de una comunidad: anuncios del RRPP y publicaciones de texto de los miembros, con me gusta, reacciones con
// emoji y comentarios. Todo vive en `posts` (posts.is_wall_post distingue las de los miembros de los anuncios),
// `post_likes`, `post_reactions` y `comments` (target_type 'post').

const (
	// MaxWallPostRunes es el largo máximo de una publicación del muro.
	MaxWallPostRunes = 2000
	// MaxWallCommentRunes es el largo máximo de un comentario del muro (el mismo que los comentarios de posts).
	MaxWallCommentRunes = 1000
	// MaxWallReactionBytes acota una reacción: un solo emoji, incluidas secuencias con tono de piel o ZWJ.
	MaxWallReactionBytes = 32

	WallPostKindAnnouncement = "announcement"
	WallPostKindPost         = "post"
)

// WallReaction es un emoji con cuántas personas lo pusieron y si quien mira es una de ellas.
type WallReaction struct {
	Emoji   string `json:"emoji"`
	Count   int    `json:"count"`
	Reacted bool   `json:"reacted"`
}

// WallPost es una publicación del muro tal como la ve un miembro.
type WallPost struct {
	ID             string         `json:"id"`
	CommunityID    string         `json:"communityId"`
	Kind           string         `json:"kind"` // "announcement" | "post"
	AuthorID       string         `json:"authorId"`
	AuthorName     string         `json:"authorName"`
	AuthorUsername string         `json:"authorUsername"`
	AuthorAvatar   string         `json:"authorAvatar"`
	AuthorRole     string         `json:"authorRole"` // "RRPP" | "MEMBER"
	IsVerified     bool           `json:"isVerified"`
	Title          *string        `json:"title,omitempty"`
	Content        string         `json:"content"`
	LongContent    *string        `json:"longContent,omitempty"`
	HeaderImageURL *string        `json:"headerImageUrl,omitempty"`
	EventID        *string        `json:"eventId,omitempty"`
	IsPinned       bool           `json:"isPinned"`
	Timestamp      time.Time      `json:"timestamp"`
	LikesCount     int            `json:"likesCount"`
	IsLiked        bool           `json:"isLiked"`
	CommentsCount  int            `json:"commentsCount"`
	Reactions      []WallReaction `json:"reactions"`
}

// NormalizeWallText recorta espacios y valida el largo. Devuelve ErrCommunityInvalid si queda vacío o se pasa.
func NormalizeWallText(text string, maxRunes int) (string, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || utf8.RuneCountInString(trimmed) > maxRunes {
		return "", ErrCommunityInvalid
	}
	return trimmed, nil
}

// IsSingleEmoji acepta un solo emoji del teclado del celular: un pictograma con sus modificadores opcionales
// (tono de piel, selector de variación, uniones ZWJ como 👩‍💻), una bandera (dos indicadores regionales) o un keycap
// (1️⃣). Rechaza letras, números sueltos, espacios y textos con más de un emoji.
func IsSingleEmoji(value string) bool {
	if value == "" || len(value) > MaxWallReactionBytes || !utf8.ValidString(value) {
		return false
	}
	runes := []rune(value)

	// Bandera: exactamente dos indicadores regionales.
	if isRegionalIndicator(runes[0]) {
		return len(runes) == 2 && isRegionalIndicator(runes[1])
	}
	// Keycap: dígito, # o * + (VS16) + U+20E3.
	if runes[0] == '#' || runes[0] == '*' || (runes[0] >= '0' && runes[0] <= '9') {
		rest := runes[1:]
		if len(rest) > 0 && rest[0] == 0xFE0F {
			rest = rest[1:]
		}
		return len(rest) == 1 && rest[0] == 0x20E3
	}

	expectBase := true
	for _, r := range runes {
		switch {
		case expectBase:
			if !isPictographic(r) {
				return false
			}
			expectBase = false
		case r == 0x200D: // ZWJ: une con el próximo pictograma.
			expectBase = true
		case r == 0xFE0F || r == 0xFE0E, r >= 0x1F3FB && r <= 0x1F3FF, r >= 0xE0020 && r <= 0xE007F:
			// Selector de variación, tono de piel o etiquetas (banderas de subdivisiones como 🏴󠁧󠁢󠁳󠁣󠁴󠁿).
		default:
			return false
		}
	}
	return !expectBase
}

func isRegionalIndicator(r rune) bool { return r >= 0x1F1E6 && r <= 0x1F1FF }

func isPictographic(r rune) bool {
	if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsSpace(r) {
		return false
	}
	switch {
	case r >= 0x1F000 && r <= 0x1FAFF: // Emoticones, símbolos y pictogramas, transporte, suplementos.
		return true
	case r >= 0x2600 && r <= 0x27BF: // Símbolos varios y dingbats (☀️ ❤️ ✨).
		return true
	case r >= 0x2300 && r <= 0x23FF: // Técnicos (⌚ ⏰).
		return true
	case r >= 0x2B00 && r <= 0x2BFF: // Flechas y figuras (⭐ ⬛).
		return true
	case r >= 0x2190 && r <= 0x21FF, r >= 0x2900 && r <= 0x297F: // Flechas (↩️ ⤴️).
		return true
	case r == 0x00A9 || r == 0x00AE || r == 0x203C || r == 0x2049 || r == 0x2122 || r == 0x2139 || r == 0x24C2 ||
		r == 0x3030 || r == 0x303D || r == 0x3297 || r == 0x3299 || (r >= 0x25A0 && r <= 0x25FF):
		return true
	}
	return false
}
