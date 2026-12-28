package postgres

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"

	"github.com/google/uuid"
	"github.com/joho/godotenv"
	"github.com/lib/pq"
)

func TestUUIDArg(t *testing.T) {
	id := uuid.NewString()
	for input, want := range map[string]interface{}{
		id:                    id,
		strings.ToUpper(id):   id,
		"":                    nil,
		"not-a-uuid":          nil,
		"danzeria-presenta-x": nil,
	} {
		if got := uuidArg(input); got != want {
			t.Errorf("uuidArg(%q) = %v, want %v", input, got, want)
		}
	}
}

// Las consultas que pasaron de `col::text = $n` a `col = $n::uuid` siguen devolviendo lo mismo con un UUID
// válido y no fallan con un id inválido (antes no coincidía con nada; ahora tampoco). Opt-in:
//
//	AFTERS_TEST_USE_LOCAL_ENV=1 go test ./internal/adapters/repository/postgres -run TestUUIDComparisonsPostgresIntegration -v
func TestUUIDComparisonsPostgresIntegration(t *testing.T) {
	dsn := os.Getenv("AFTERS_TEST_DATABASE_URL")
	if dsn == "" && os.Getenv("AFTERS_TEST_USE_LOCAL_ENV") == "1" {
		values, err := godotenv.Read("../../../../.env")
		if err != nil {
			t.Fatal(err)
		}
		dsn = values["DATABASE_URL"]
	}
	if dsn == "" {
		t.Skip("set AFTERS_TEST_DATABASE_URL (or AFTERS_TEST_USE_LOCAL_ENV=1) to run the PostgreSQL integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := "uuid_args_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+pq.QuoteIdentifier(schema)); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := admin.Exec(`DROP SCHEMA ` + pq.QuoteIdentifier(schema) + ` CASCADE`); err != nil {
			t.Errorf("isolated schema cleanup: %v", err)
		}
	}()
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	parsed.Host = strings.Replace(parsed.Host, "-pooler.", ".", 1)
	params := parsed.Query()
	params.Set("options", "-c search_path="+schema)
	parsed.RawQuery = params.Encode()
	db, err := sql.Open("postgres", parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var actual string
	if err := db.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&actual); err != nil || actual != schema {
		t.Fatalf("refusing to run fixtures outside the isolated schema: %q (%v)", actual, err)
	}
	mustExec := func(query string, args ...interface{}) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	for _, ddl := range []string{
		`CREATE TABLE users(id UUID PRIMARY KEY, name TEXT, username TEXT UNIQUE, avatar_url TEXT, is_kyc_verified BOOLEAN DEFAULT FALSE,
		 followers TEXT[] DEFAULT '{}', following TEXT[] DEFAULT '{}', updated_at TIMESTAMPTZ DEFAULT now(),
		 is_private BOOLEAN DEFAULT FALSE, suspended_at TIMESTAMPTZ)`,
		`CREATE TABLE events(test_only BOOLEAN NOT NULL DEFAULT false, id UUID PRIMARY KEY DEFAULT gen_random_uuid(), title VARCHAR NOT NULL, producer_id UUID, date TIMESTAMP NOT NULL,
		 end_date TIMESTAMPTZ, location VARCHAR NOT NULL DEFAULT 'Montevideo', latitude DOUBLE PRECISION, longitude DOUBLE PRECISION,
		 cinematic_banner_url TEXT, description TEXT, lineup TEXT[], genre VARCHAR(100), price NUMERIC(10,2), is_featured BOOLEAN,
		 created_at TIMESTAMP, ticket_tiers JSONB, ticket_source TEXT, ticket_url TEXT, ticket_info_fetched_at TIMESTAMP,
		 geofence_radius_meters INTEGER, department TEXT, country TEXT, city TEXT, sponsored_position SMALLINT)`,
		`CREATE TABLE event_testers(user_id UUID PRIMARY KEY)`,
		`CREATE TABLE event_rsvps(user_id UUID NOT NULL, event_id UUID NOT NULL, status VARCHAR, created_at TIMESTAMP DEFAULT now(), PRIMARY KEY(user_id, event_id))`,
		`CREATE TABLE comments(id UUID PRIMARY KEY, target_type TEXT, target_id UUID, author_id UUID, content TEXT, timestamp TIMESTAMPTZ)`,
		`CREATE TABLE user_blocks(blocker_id UUID NOT NULL, blocked_id UUID NOT NULL, created_at TIMESTAMPTZ NOT NULL DEFAULT now(), PRIMARY KEY(blocker_id, blocked_id))`,
		`CREATE TABLE event_attendance(user_id UUID NOT NULL, event_id UUID NOT NULL, confirmed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(), source TEXT NOT NULL,
		 departed_at TIMESTAMPTZ, PRIMARY KEY(user_id, event_id))`,
		`CREATE TABLE event_surveys(id UUID PRIMARY KEY, user_id UUID NOT NULL, event_id UUID NOT NULL, UNIQUE(user_id, event_id))`,
		`CREATE TABLE dance_sessions(id UUID PRIMARY KEY, user_id UUID NOT NULL, event_id UUID NOT NULL, steps_count INT NOT NULL DEFAULT 0,
		 start_time TIMESTAMPTZ, end_time TIMESTAMPTZ, is_validated BOOLEAN, created_at TIMESTAMPTZ, UNIQUE(user_id, event_id))`,
		`CREATE TABLE posts(id UUID PRIMARY KEY, author_id UUID, community_id UUID, event_id UUID, title TEXT, content TEXT, long_content TEXT,
		 header_image_url TEXT, timestamp TIMESTAMPTZ NOT NULL DEFAULT now(), is_featured BOOLEAN NOT NULL DEFAULT FALSE,
		 is_pinned BOOLEAN NOT NULL DEFAULT FALSE, hidden_at TIMESTAMPTZ, is_wall_post BOOLEAN NOT NULL DEFAULT FALSE)`,
		`CREATE TABLE post_likes(post_id UUID NOT NULL, user_id UUID NOT NULL, created_at TIMESTAMPTZ DEFAULT now(), PRIMARY KEY(post_id, user_id))`,
	} {
		mustExec(ddl)
	}
	events := NewEventRepository(db).(*EventRepository)
	if err := events.InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := NewArtistRepository(db).InitSchema(ctx); err != nil {
		t.Fatal(err)
	}

	ana, beto, caro := uuid.NewString(), uuid.NewString(), uuid.NewString()
	// Un valor basura en el array no rompe la lista de seguidores (antes tampoco).
	mustExec(`INSERT INTO users(id, name, username, followers, following) VALUES
		($1::uuid, 'Ana', 'ana', ARRAY[$2::text, 'basura'], ARRAY[$2::text, $3::text]),
		($2::uuid, 'Beto', 'beto', ARRAY[$1::text], ARRAY[$1::text, $3::text]),
		($3::uuid, 'Caro', 'caro', ARRAY[$2::text], '{}')`, ana, beto, caro)
	party, past := uuid.NewString(), uuid.NewString()
	mustExec(`INSERT INTO events(id, title, date, latitude, longitude, geofence_radius_meters) VALUES
		($1, 'Fiesta', (NOW() AT TIME ZONE 'America/Montevideo') - INTERVAL '1 hour', -34.9, -56.2, 300),
		($2, 'Pasada', (NOW() AT TIME ZONE 'America/Montevideo') - INTERVAL '3 days', -34.9, -56.2, 300)`, party, past)
	mustExec(`INSERT INTO event_rsvps(user_id, event_id, status) VALUES ($1, $3, 'going'), ($2, $3, 'going')`, ana, beto, party)
	mustExec(`INSERT INTO event_attendance(user_id, event_id, source) VALUES ($1, $2, 'geofence')`, ana, past)
	commentID := uuid.NewString()
	mustExec(`INSERT INTO comments(id, target_type, target_id, author_id, content, timestamp) VALUES ($1, 'event', $2, $3, 'hola', NOW())`, commentID, party, beto)
	artistID := uuid.NewString()
	mustExec(`INSERT INTO artists(id, name, artist_type) VALUES ($1, 'DJ', 'dj')`, artistID)
	mustExec(`INSERT INTO event_artists(event_id, artist_id) VALUES ($1, $2)`, party, artistID)
	communityID, postID := uuid.NewString(), uuid.NewString()
	mustExec(`INSERT INTO posts(id, author_id, title, content) VALUES ($1, $2, 'Post', 'x')`, postID, beto)
	mustExec(`INSERT INTO posts(id, author_id, community_id, title, content) VALUES ($1, $2, $3, 'Anuncio', 'x')`, uuid.NewString(), beto, communityID)
	mustExec(`INSERT INTO post_likes(post_id, user_id) VALUES ($1, $2)`, postID, ana)
	mustExec(`INSERT INTO comments(id, target_type, target_id, author_id, content, timestamp) VALUES ($1, 'post', $2, $3, 'bien', NOW())`, uuid.NewString(), postID, caro)
	const bad = "not-a-uuid"

	// ---- eventos
	list, _, err := events.GetEvents(ctx, domain.EventFilter{}, ana)
	if err != nil || len(list) != 1 || list[0].UserRSVP == nil || *list[0].UserRSVP != "going" {
		t.Fatalf("GetEvents with viewer: %+v %v", list, err)
	}
	if list, _, err = events.GetEvents(ctx, domain.EventFilter{}, bad); err != nil || len(list) != 1 || list[0].UserRSVP != nil {
		t.Fatalf("GetEvents with invalid viewer: %+v %v", list, err)
	}
	if event, err := events.GetEventByID(ctx, party, strings.ToUpper(ana)); err != nil || event.UserRSVP == nil {
		t.Fatalf("GetEventByID: %+v %v", event, err)
	}
	if going, _, status, err := events.RSVPEvent(ctx, caro, party, "going"); err != nil || going != 3 || status != "going" {
		t.Fatalf("RSVPEvent: %d %s %v", going, status, err)
	}
	if _, _, _, err := events.RSVPEvent(ctx, caro, bad, "going"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("RSVPEvent with invalid event: %v", err)
	}
	if _, _, _, err := events.RSVPEvent(ctx, bad, party, "going"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("RSVPEvent with invalid user: %v", err)
	}
	if attendees, total, err := events.GetFollowedGoingAttendees(ctx, party, beto, 20, 0); err != nil || total != 2 || len(attendees) != 2 {
		t.Fatalf("GetFollowedGoingAttendees: %d %+v %v", total, attendees, err)
	}
	if _, _, err := events.GetFollowedGoingAttendees(ctx, bad, beto, 20, 0); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("GetFollowedGoingAttendees with invalid event: %v", err)
	}
	if comments, total, err := events.GetEventComments(ctx, party, ana, 20, 0); err != nil || total != 1 || len(comments) != 1 {
		t.Fatalf("GetEventComments: %d %v", total, err)
	}
	if comment, err := events.CreateEventComment(ctx, party, ana, "otra"); err != nil || comment.AuthorUsername != "ana" {
		t.Fatalf("CreateEventComment: %+v %v", comment, err)
	}
	if surveys, err := events.GetPendingSurveys(ctx, ana); err != nil || len(surveys) != 1 || surveys[0].ID != past {
		t.Fatalf("GetPendingSurveys: %+v %v", surveys, err)
	}
	if surveys, err := events.GetPendingSurveys(ctx, bad); err != nil || len(surveys) != 0 {
		t.Fatalf("GetPendingSurveys with invalid user: %+v %v", surveys, err)
	}
	if err := events.UpdateEventBanner(ctx, party, "banner.jpg"); err != nil {
		t.Fatalf("UpdateEventBanner: %v", err)
	}
	if err := events.UpdateEventBanner(ctx, bad, "banner.jpg"); err == nil {
		t.Fatal("UpdateEventBanner with invalid id should report not found")
	}
	if live, _, err := events.GetLiveEventStatus(ctx, ana, -34.9, -56.2); err != nil || live.ID != party {
		t.Fatalf("GetLiveEventStatus: %+v %v", live, err)
	}
	if _, _, err := events.GetLiveEventStatus(ctx, bad, -34.9, -56.2); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("GetLiveEventStatus with invalid user: %v", err)
	}
	if today, err := events.GetTodayGoingEvent(ctx, beto); err != nil || today.ID != party {
		t.Fatalf("GetTodayGoingEvent: %+v %v", today, err)
	}
	if _, err := events.GetTodayGoingEvent(ctx, bad); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("GetTodayGoingEvent with invalid user: %v", err)
	}
	if lineup, err := NewArtistRepository(db).GetEventLineup(ctx, party); err != nil || len(lineup) != 1 {
		t.Fatalf("GetEventLineup: %+v %v", lineup, err)
	}
	if lineup, err := NewArtistRepository(db).GetEventLineup(ctx, bad); err != nil || len(lineup) != 0 {
		t.Fatalf("GetEventLineup with invalid id: %+v %v", lineup, err)
	}

	// ---- posts
	posts := NewPostRepository(db)
	if feed, err := posts.GetFollowingPosts(ctx, ana, 20, 0); err != nil || len(feed) != 2 {
		t.Fatalf("GetFollowingPosts: %d %v", len(feed), err)
	}
	if feed, err := posts.GetFollowingPosts(ctx, bad, 20, 0); err != nil || len(feed) != 0 {
		t.Fatalf("GetFollowingPosts with invalid viewer: %d %v", len(feed), err)
	}
	if mine, err := posts.GetUserPosts(ctx, beto, 20, 0); err != nil || len(mine) != 1 {
		t.Fatalf("GetUserPosts: %d %v", len(mine), err)
	}
	if post, err := posts.GetPostByID(ctx, postID, ana); err != nil || !post.IsLiked || post.LikesCount != 1 {
		t.Fatalf("GetPostByID: %+v %v", post, err)
	}
	if post, err := posts.GetPostByID(ctx, postID, ""); err != nil || post.IsLiked {
		t.Fatalf("GetPostByID anonymous: %+v %v", post, err)
	}
	if community, total, err := posts.GetCommunityPosts(ctx, communityID, 20, 0); err != nil || total != 1 || len(community) != 1 {
		t.Fatalf("GetCommunityPosts: %d %v", total, err)
	}
	if _, total, err := posts.GetCommunityPosts(ctx, "mi-comunidad", 20, 0); err != nil || total != 0 {
		t.Fatalf("GetCommunityPosts with a slug: %d %v", total, err)
	}
	if comments, total, err := posts.GetPostComments(ctx, postID, "", 20, 0); err != nil || total != 1 || len(comments) != 1 {
		t.Fatalf("GetPostComments: %d %v", total, err)
	}
	if comment, err := posts.CreatePostComment(ctx, postID, ana, "dale"); err != nil || comment.AuthorUsername != "ana" {
		t.Fatalf("CreatePostComment: %+v %v", comment, err)
	}
	// Un id que no es UUID no existe: mismo error que un post inexistente (los handlers responden 404).
	if _, err := posts.CreatePostComment(ctx, bad, ana, "dale"); !errors.Is(err, errPostNotFound) {
		t.Fatalf("CreatePostComment with invalid post: %v", err)
	}

	// ---- personas
	users := NewUserRepository(db)
	followers, total, err := users.ListFollowers(ctx, ana, beto, 20, 0)
	if err != nil || total != 1 || len(followers) != 1 || followers[0].Username != "beto" {
		t.Fatalf("ListFollowers: %d %+v %v", total, followers, err)
	}
	following, total, err := users.ListFollowing(ctx, beto, ana, 20, 0)
	if err != nil || total != 2 || len(following) != 2 || following[0].Username != "caro" || !following[0].IsFollowing || following[1].IsFollowing {
		t.Fatalf("ListFollowing: %d %+v %v", total, following, err)
	}
	if _, total, err := users.ListFollowers(ctx, bad, "", 20, 0); err != nil || total != 0 {
		t.Fatalf("ListFollowers with invalid id: %d %v", total, err)
	}
	if err := users.SetInterests(ctx, ana, []string{"techno"}); err != nil {
		t.Fatalf("SetInterests: %v", err)
	}
	if genres, answered, err := users.GetInterests(ctx, ana); err != nil || !answered || len(genres) != 1 {
		t.Fatalf("GetInterests: %v %v %v", genres, answered, err)
	}
	if _, _, err := users.GetInterests(ctx, bad); err == nil {
		t.Fatal("GetInterests with invalid id should report not found")
	}
	if err := users.SetPrivate(ctx, caro, true); err != nil {
		t.Fatalf("SetPrivate: %v", err)
	}
	if err := users.CreateFollowRequest(ctx, ana, caro); err != nil {
		t.Fatalf("CreateFollowRequest: %v", err)
	}
	if exists, err := users.HasFollowRequest(ctx, ana, caro); err != nil || !exists {
		t.Fatalf("HasFollowRequest: %v %v", exists, err)
	}
	if requests, err := users.ListFollowRequests(ctx, caro); err != nil || len(requests) != 1 {
		t.Fatalf("ListFollowRequests: %+v %v", requests, err)
	}
	if deleted, err := users.DeleteFollowRequest(ctx, ana, caro); err != nil || !deleted {
		t.Fatalf("DeleteFollowRequest: %v %v", deleted, err)
	}
	if exists, err := users.HasFollowRequest(ctx, bad, caro); err != nil || exists {
		t.Fatalf("HasFollowRequest with invalid id: %v %v", exists, err)
	}

	// ---- bloqueos (notificaciones)
	mustExec(`INSERT INTO user_blocks(blocker_id, blocked_id) VALUES ($1, $2)`, caro, ana)
	notifications := NewNotificationRepository(db)
	if blocked, err := notifications.blockedPair(ctx, ana, caro); err != nil || !blocked {
		t.Fatalf("blockedPair: %v %v", blocked, err)
	}
	if blocked, err := notifications.blockedPair(ctx, ana, bad); err != nil || blocked {
		t.Fatalf("blockedPair with invalid id: %v %v", blocked, err)
	}
}
