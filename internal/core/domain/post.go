package domain

import (
	"errors"
	"time"
)

var (
	// ErrPostNotFound: el post no existe (mismo texto que ya reconocen los handlers: "post not found" → 404).
	ErrPostNotFound = errors.New("post not found")
	// ErrNotPostAuthor: solo quien publicó el post lo puede borrar.
	ErrNotPostAuthor = errors.New("only the author can delete this post")
)

type Post struct {
	IsPinned       bool      `json:"isPinned"`
	ID             string    `json:"id"`
	AuthorID       string    `json:"authorId"`
	EventID        *string   `json:"eventId,omitempty"`
	CommunityID    *string   `json:"communityId,omitempty"`
	Title          *string   `json:"title,omitempty"`
	Content        string    `json:"content"`
	LongContent    *string   `json:"longContent,omitempty"`
	HeaderImageURL *string   `json:"headerImageUrl"`
	Timestamp      time.Time `json:"timestamp"`
	IsFeatured     bool      `json:"isFeatured"`
	// Campos extra que pueden venir hidratados
	AuthorName string `json:"authorName"`
	// AuthorUsername permite abrir el perfil del autor o bloquearlo desde el post.
	AuthorUsername string   `json:"authorUsername,omitempty"`
	AuthorAvatar   string   `json:"authorAvatar"`
	IsVerified     bool     `json:"isVerified"`
	LikesCount     int      `json:"likesCount"`
	IsLiked        bool     `json:"isLiked"`
	Tags           []string `json:"tags"`
}
