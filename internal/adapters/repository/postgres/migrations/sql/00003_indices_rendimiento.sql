-- +goose NO TRANSACTION
-- Índices para consultas frecuentes que hoy recorren la tabla entera (ver Conocimiento/12-rendimiento-backend.md
-- en la carpeta del proyecto). CONCURRENTLY no bloquea escrituras mientras se construye, pero no puede ir en una
-- transacción: por eso NO TRANSACTION. Si una construcción se corta, el índice queda inválido y IF NOT EXISTS lo
-- saltea: revisar con `SELECT indexrelid::regclass FROM pg_index WHERE NOT indisvalid;`, borrarlo y volver a correr.
-- Todos son IF NOT EXISTS: si ya se crearon a mano (por ejemplo con parches/.../indices-rendimiento.sql), no hacen nada.

-- +goose Up
-- Ranking en vivo de la fiesta (GetEventLiveRanking, cada 6 s por espectador) y rankings de crew por fiesta:
-- filtran dance_sessions y event_attendance por event_id. Las claves existentes empiezan por user_id.
CREATE INDEX CONCURRENTLY IF NOT EXISTS dance_sessions_event_idx ON dance_sessions (event_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS event_attendance_event_idx ON event_attendance (event_id);

-- Comentarios de un post (GetPostComments), igual que event_comments_target_time_idx para fiestas.
CREATE INDEX CONCURRENTLY IF NOT EXISTS post_comments_target_time_idx
	ON comments (target_id, timestamp DESC, id DESC) WHERE target_type = 'post';

-- Feed global (GetGlobalPosts, GET /v1/posts): los más nuevos primero sin ordenar todos los posts.
CREATE INDEX CONCURRENTLY IF NOT EXISTS posts_global_feed_idx
	ON posts (timestamp DESC) WHERE community_id IS NULL AND hidden_at IS NULL;

-- Posts de un perfil (GetUserPosts).
CREATE INDEX CONCURRENTLY IF NOT EXISTS posts_author_profile_idx
	ON posts (author_id, timestamp DESC) WHERE community_id IS NULL AND hidden_at IS NULL;

-- Lista de chats de una persona (GetUserChats): la clave de chat_participants empieza por chat_id.
CREATE INDEX CONCURRENTLY IF NOT EXISTS chat_participants_user_idx ON chat_participants (user_id);

-- Bloqueos vistos desde quien fue bloqueado (notBlockedSQL, blockedPair): la clave empieza por blocker_id.
CREATE INDEX CONCURRENTLY IF NOT EXISTS user_blocks_blocked_idx ON user_blocks (blocked_id, blocker_id);

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS user_blocks_blocked_idx;
DROP INDEX CONCURRENTLY IF EXISTS chat_participants_user_idx;
DROP INDEX CONCURRENTLY IF EXISTS posts_author_profile_idx;
DROP INDEX CONCURRENTLY IF EXISTS posts_global_feed_idx;
DROP INDEX CONCURRENTLY IF EXISTS post_comments_target_time_idx;
DROP INDEX CONCURRENTLY IF EXISTS event_attendance_event_idx;
DROP INDEX CONCURRENTLY IF EXISTS dance_sessions_event_idx;
