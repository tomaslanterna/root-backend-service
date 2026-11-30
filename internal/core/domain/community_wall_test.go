package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestIsSingleEmojiAcceptsKeyboardEmojis(t *testing.T) {
	for _, emoji := range []string{"🔥", "❤️", "❤", "😂", "👍🏽", "👩‍💻", "👨‍👩‍👧‍👦", "🏳️‍🌈", "🇺🇾", "🇦🇷", "1️⃣", "#️⃣", "✨", "⭐", "🫶", "🪩", "🏴󠁧󠁢󠁳󠁣󠁴󠁿"} {
		if !IsSingleEmoji(emoji) {
			t.Errorf("%q should be accepted", emoji)
		}
	}
}

func TestIsSingleEmojiRejectsTextAndSeveralEmojis(t *testing.T) {
	for _, value := range []string{"", " ", "a", "ok", "1", "#", "🔥🔥", "🔥 ", "😂a", "🇺🇾🇦🇷", "🇺", "‍", "👍🏽👍", "<script>", strings.Repeat("👍", 20), "‍🔥", "🔥‍"} {
		if IsSingleEmoji(value) {
			t.Errorf("%q should be rejected", value)
		}
	}
}

func TestNormalizeWallText(t *testing.T) {
	if text, err := NormalizeWallText("  hola  ", 10); err != nil || text != "hola" {
		t.Fatalf("got %q %v", text, err)
	}
	for _, value := range []string{"", "   \n ", strings.Repeat("ñ", 11)} {
		if _, err := NormalizeWallText(value, 10); !errors.Is(err, ErrCommunityInvalid) {
			t.Errorf("%q: %v", value, err)
		}
	}
	if _, err := NormalizeWallText(strings.Repeat("ñ", 10), 10); err != nil {
		t.Fatal("limit counts characters, not bytes")
	}
}
