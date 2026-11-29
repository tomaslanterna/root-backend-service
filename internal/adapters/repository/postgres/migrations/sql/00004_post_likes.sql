-- Likes de posts. Hasta ahora la tabla la creaba PostRepository.ToggleLike la primera vez que alguien daba like
-- (no estaba en ningún InitSchema), así que una base nueva no la tenía. Mismo DDL que ToggleLike: si la tabla ya
-- existe en producción, esta migración no la cambia.

-- +goose Up
CREATE TABLE IF NOT EXISTS post_likes (
	post_id    UUID NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
	user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
	PRIMARY KEY (post_id, user_id)
);
-- La PK cubre los conteos por post; este índice cubre el FK a users (borrado de cuenta en cascada).
CREATE INDEX IF NOT EXISTS post_likes_user_idx ON post_likes (user_id);

-- +goose Down
-- Sin bajada: borrar la tabla perdería datos de producción.
