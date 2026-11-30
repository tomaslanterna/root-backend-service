package services

import (
	"context"
	"errors"
	"strings"
	"testing"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

type wallCommunityStub struct {
	ports.CommunityRepository
	community *domain.Community
	err       error
}

func (s *wallCommunityStub) GetCommunityByIDOrSlug(context.Context, string, string) (*domain.Community, error) {
	if s.err != nil {
		return nil, s.err
	}
	copy := *s.community
	return &copy, nil
}

type wallRepoStub struct {
	ports.CommunityWallRepository
	calls        []string
	announcement bool
	communityID  string
	content      string
	emoji        string
}

func (s *wallRepoStub) ListWallPosts(_ context.Context, communityID, _ string, limit, _ int) ([]domain.WallPost, int, error) {
	s.calls = append(s.calls, "list")
	s.communityID = communityID
	return []domain.WallPost{}, 0, nil
}
func (s *wallRepoStub) CreateWallPost(_ context.Context, communityID, _, content string, announcement bool) (string, error) {
	s.calls = append(s.calls, "create")
	s.communityID, s.content, s.announcement = communityID, content, announcement
	return "post-1", nil
}
func (s *wallRepoStub) GetWallPost(_ context.Context, _, postID, _ string) (*domain.WallPost, error) {
	return &domain.WallPost{ID: postID, Content: s.content}, nil
}
func (s *wallRepoStub) ToggleWallLike(context.Context, string, string, string) (bool, int, error) {
	s.calls = append(s.calls, "like")
	return true, 1, nil
}
func (s *wallRepoStub) ToggleWallReaction(_ context.Context, _, _, _, emoji string) ([]domain.WallReaction, error) {
	s.calls = append(s.calls, "react")
	s.emoji = emoji
	return []domain.WallReaction{{Emoji: emoji, Count: 1, Reacted: true}}, nil
}
func (s *wallRepoStub) CreateWallComment(_ context.Context, _, postID, authorID, content string) (*domain.EventComment, error) {
	s.calls = append(s.calls, "comment")
	s.content = content
	return &domain.EventComment{ID: "comment-1", TargetID: postID, AuthorID: authorID, Content: content}, nil
}

type wallModeratorStub struct {
	seen  []string
	block bool
}

func (m *wallModeratorStub) ValidateContent(_ context.Context, text string) error {
	m.seen = append(m.seen, text)
	if m.block {
		return domain.ErrContentPolicyViolation
	}
	return nil
}

type wallNotificationsStub struct {
	ports.NotificationPublisher
	sent []string
}

func (n *wallNotificationsStub) NotifyCommunityAnnouncement(context.Context, string, string, string) error {
	n.sent = append(n.sent, "announcement")
	return nil
}
func (n *wallNotificationsStub) NotifyPostLike(context.Context, string, string) error {
	n.sent = append(n.sent, "like")
	return nil
}
func (n *wallNotificationsStub) NotifyPostComment(context.Context, string, string, string) error {
	n.sent = append(n.sent, "comment")
	return nil
}

func newWallService(community *domain.Community, moderator *wallModeratorStub) (ports.CommunityWallService, *wallRepoStub, *wallNotificationsStub) {
	repo := &wallRepoStub{}
	notifications := &wallNotificationsStub{}
	return NewCommunityWallService(repo, &wallCommunityStub{community: community}, moderator, notifications), repo, notifications
}

func TestWallIsOnlyForMembersAndStaff(t *testing.T) {
	ctx := context.Background()
	outsider := &domain.Community{ID: "c-uuid"}
	service, repo, _ := newWallService(outsider, &wallModeratorStub{})

	if _, _, err := service.ListWall(ctx, "techno", "user-1", 10, 0); !errors.Is(err, domain.ErrCommunityForbidden) {
		t.Fatalf("non member list: %v", err)
	}
	if _, err := service.CreateWallPost(ctx, "techno", "user-1", "hola"); !errors.Is(err, domain.ErrCommunityForbidden) {
		t.Fatalf("non member post: %v", err)
	}
	if _, _, err := service.ToggleLike(ctx, "techno", "p", "user-1"); !errors.Is(err, domain.ErrCommunityForbidden) {
		t.Fatalf("non member like: %v", err)
	}
	if _, err := service.CreateComment(ctx, "techno", "p", "user-1", "hola"); !errors.Is(err, domain.ErrCommunityForbidden) {
		t.Fatalf("non member comment: %v", err)
	}
	if _, _, err := service.ListWall(ctx, "techno", "", 10, 0); !errors.Is(err, domain.ErrCommunityForbidden) {
		t.Fatalf("anonymous list: %v", err)
	}
	if len(repo.calls) != 0 {
		t.Fatalf("forbidden requests reached the repository: %v", repo.calls)
	}

	member, _, _ := newWallService(&domain.Community{ID: "c-uuid", IsMember: true}, &wallModeratorStub{})
	if _, _, err := member.ListWall(ctx, "techno", "user-1", 10, 0); err != nil {
		t.Fatalf("member list: %v", err)
	}
	staff, staffRepo, _ := newWallService(&domain.Community{ID: "c-uuid", CanPublish: true}, &wallModeratorStub{})
	if _, _, err := staff.ListWall(ctx, "techno", "rrpp", 10, 0); err != nil || staffRepo.communityID != "c-uuid" {
		t.Fatalf("staff list: %v (community %q: the slug must be resolved to the id)", err, staffRepo.communityID)
	}
}

func TestWallPostIsModeratedTrimmedAndTyped(t *testing.T) {
	ctx := context.Background()
	moderator := &wallModeratorStub{}
	service, repo, notifications := newWallService(&domain.Community{ID: "c-uuid", IsMember: true}, moderator)
	post, err := service.CreateWallPost(ctx, "techno", "user-1", "  ¿Quién va el sábado?  ")
	if err != nil {
		t.Fatal(err)
	}
	if repo.content != "¿Quién va el sábado?" || post.Content != repo.content || repo.announcement {
		t.Fatalf("member post stored as %+v", repo)
	}
	if len(moderator.seen) != 1 || moderator.seen[0] != "¿Quién va el sábado?" {
		t.Fatalf("moderator saw %v", moderator.seen)
	}
	if len(notifications.sent) != 0 {
		t.Fatalf("a member post must not notify the whole community: %v", notifications.sent)
	}

	staff, staffRepo, staffNotifications := newWallService(&domain.Community{ID: "c-uuid", IsMember: true, CanPublish: true}, &wallModeratorStub{})
	if _, err := staff.CreateWallPost(ctx, "techno", "rrpp", "Nueva fecha"); err != nil {
		t.Fatal(err)
	}
	if !staffRepo.announcement || len(staffNotifications.sent) != 1 || staffNotifications.sent[0] != "announcement" {
		t.Fatalf("staff post must be an announcement and notify: %+v %v", staffRepo, staffNotifications.sent)
	}
}

func TestWallRejectsEmptyLongAndViolatingText(t *testing.T) {
	ctx := context.Background()
	blocked := &wallModeratorStub{block: true}
	service, repo, _ := newWallService(&domain.Community{ID: "c-uuid", IsMember: true}, blocked)
	if _, err := service.CreateWallPost(ctx, "techno", "user-1", "   "); !errors.Is(err, domain.ErrCommunityInvalid) {
		t.Fatalf("empty: %v", err)
	}
	if _, err := service.CreateWallPost(ctx, "techno", "user-1", strings.Repeat("a", domain.MaxWallPostRunes+1)); !errors.Is(err, domain.ErrCommunityInvalid) {
		t.Fatalf("long: %v", err)
	}
	if _, err := service.CreateComment(ctx, "techno", "p", "user-1", strings.Repeat("a", domain.MaxWallCommentRunes+1)); !errors.Is(err, domain.ErrCommunityInvalid) {
		t.Fatalf("long comment: %v", err)
	}
	if _, err := service.CreateWallPost(ctx, "techno", "user-1", "insulto"); !errors.Is(err, domain.ErrContentPolicyViolation) {
		t.Fatalf("post moderation: %v", err)
	}
	if _, err := service.CreateComment(ctx, "techno", "p", "user-1", "insulto"); !errors.Is(err, domain.ErrContentPolicyViolation) {
		t.Fatalf("comment moderation: %v", err)
	}
	if len(repo.calls) != 0 {
		t.Fatalf("rejected content was stored: %v", repo.calls)
	}
}

func TestWallReactionsOnlyTakeOneEmoji(t *testing.T) {
	ctx := context.Background()
	service, repo, _ := newWallService(&domain.Community{ID: "c-uuid", IsMember: true}, &wallModeratorStub{})
	for _, bad := range []string{"", "jaja", "🔥🔥", "<b>"} {
		if _, err := service.ToggleReaction(ctx, "techno", "p", "user-1", bad); !errors.Is(err, domain.ErrCommunityInvalid) {
			t.Fatalf("%q: %v", bad, err)
		}
	}
	reactions, err := service.ToggleReaction(ctx, "techno", "p", "user-1", " 🔥 ")
	if err != nil || repo.emoji != "🔥" || len(reactions) != 1 {
		t.Fatalf("valid reaction: %v %q %v", err, repo.emoji, reactions)
	}
}

func TestWallLikeAndCommentNotifyTheAuthor(t *testing.T) {
	ctx := context.Background()
	service, _, notifications := newWallService(&domain.Community{ID: "c-uuid", IsMember: true}, &wallModeratorStub{})
	if _, _, err := service.ToggleLike(ctx, "techno", "p", "user-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.CreateComment(ctx, "techno", "p", "user-1", "¡Vamos!"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(notifications.sent, ",") != "like,comment" {
		t.Fatalf("notifications: %v", notifications.sent)
	}
}
