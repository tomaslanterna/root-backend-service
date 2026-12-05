package services

import (
	"context"
	"errors"
	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
	"strings"
	"sync"
)

type postService struct {
	postRepo      ports.PostRepository
	communityRepo ports.CommunityRepository
	notifications ports.NotificationPublisher
	moderator     ports.ContentModerationService
}

// UsePostModerator revisa el texto de posts, anuncios y comentarios antes de guardarlos.
func UsePostModerator(service ports.PostService, moderator ports.ContentModerationService) {
	if s, ok := service.(*postService); ok {
		s.moderator = moderator
	}
}

// moderate devuelve domain.ErrContentPolicyViolation si el texto infringe las normas. Sin moderador no revisa.
func (s *postService) moderate(ctx context.Context, parts ...string) error {
	if s.moderator == nil {
		return nil
	}
	text := strings.TrimSpace(strings.Join(parts, "\n"))
	if text == "" {
		return nil
	}
	return s.moderator.ValidateContent(ctx, text)
}

// ErrInvalidPostImage: la imagen del post no es una que subió su autor con POST /v1/posts/image.
var ErrInvalidPostImage = errors.New("invalid post image")

// validPostImage acepta como imagen solo una key propia de S3 (posts/<autor>/...) o una URL https. Antes se aceptaba
// cualquier key del bucket y la API la devolvía firmada (por ejemplo kyc/<sesión>/face.jpg, avatares o flyers ajenos).
func validPostImage(image *string, authorID string) error {
	if image == nil || *image == "" {
		return nil
	}
	value := *image
	if strings.HasPrefix(value, "https://") {
		return nil
	}
	if authorID != "" && strings.HasPrefix(value, "posts/"+authorID+"/") && !strings.Contains(value, "..") {
		return nil
	}
	return ErrInvalidPostImage
}

func titleText(title *string) string {
	if title == nil {
		return ""
	}
	return *title
}

func NewPostService(repo ports.PostRepository, communityRepo ports.CommunityRepository, publishers ...ports.NotificationPublisher) ports.PostService {
	service := &postService{
		postRepo:      repo,
		communityRepo: communityRepo,
	}
	if len(publishers) > 0 {
		service.notifications = publishers[0]
	}
	return service
}

// GetUserPosts lista los posts de un perfil (el acceso a perfiles privados se controla antes).
func (s *postService) GetUserPosts(ctx context.Context, authorID string, limit, offset int) ([]domain.Post, error) {
	return s.postRepo.GetUserPosts(ctx, authorID, limit, offset)
}

func (s *postService) GetFeeds(ctx context.Context, userID string, includeFeeds []string, pagination map[string]int) (map[string]ports.FeedData, error) {
	result := make(map[string]ports.FeedData)
	var mu sync.Mutex
	var wg sync.WaitGroup

	errChan := make(chan error, len(includeFeeds))

	for _, feed := range includeFeeds {
		feedType := feed // capture loop variable

		wg.Add(1)
		go func() {
			defer wg.Done()
			var posts []domain.Post
			var err error

			page := pagination[feedType+"_page"]
			limit := pagination[feedType+"_limit"]
			if page < 1 {
				page = 1
			}
			if limit < 1 {
				limit = 20
			}
			offset := (page - 1) * limit

			// Request limit + 1 to check if there is a next page
			fetchLimit := limit + 1

			switch feedType {
			case "global":
				posts, err = s.postRepo.GetGlobalPosts(ctx, userID, fetchLimit, offset)
			case "featured":
				posts, err = s.postRepo.GetFeaturedPosts(ctx, userID, fetchLimit, offset)
			case "following":
				if userID == "" {
					// Graceful fallback
					posts = []domain.Post{}
				} else {
					posts, err = s.postRepo.GetFollowingPosts(ctx, userID, fetchLimit, offset)
				}
			}

			if err != nil {
				errChan <- err
				return
			}

			if posts == nil {
				posts = []domain.Post{}
			}

			hasMore := false
			if len(posts) > limit {
				hasMore = true
				posts = posts[:limit] // trim the extra item used for checking
			}

			mu.Lock()
			result[feedType] = ports.FeedData{
				Data: posts,
				Pagination: map[string]interface{}{
					"page":     page,
					"limit":    limit,
					"has_more": hasMore,
					// total_items and total_pages are intentionally omitted for performance
				},
			}
			mu.Unlock()
		}()
	}

	wg.Wait()
	close(errChan)

	for err := range errChan {
		if err != nil {
			return nil, err
		}
	}

	return result, nil
}

func (s *postService) GetPostByID(ctx context.Context, id string, currentUserID string) (*domain.Post, error) {
	return s.postRepo.GetPostByID(ctx, id, currentUserID)
}

func (s *postService) ToggleLike(ctx context.Context, postID, userID string) (bool, int, error) {
	liked, count, err := s.postRepo.ToggleLike(ctx, postID, userID)
	if err == nil && liked && s.notifications != nil {
		_ = s.notifications.NotifyPostLike(ctx, userID, postID)
	}
	return liked, count, err
}

func (s *postService) GetPostComments(ctx context.Context, postID, viewerID string, limit, offset int) ([]domain.EventComment, int, error) {
	return s.postRepo.GetPostComments(ctx, postID, viewerID, limit, offset)
}

func (s *postService) CreatePostComment(ctx context.Context, postID, authorID, content string) (*domain.EventComment, error) {
	if err := s.moderate(ctx, content); err != nil {
		return nil, err
	}
	comment, err := s.postRepo.CreatePostComment(ctx, postID, authorID, content)
	if err == nil && comment != nil && s.notifications != nil {
		_ = s.notifications.NotifyPostComment(ctx, authorID, postID, comment.ID)
	}
	return comment, err
}

func (s *postService) CreatePost(ctx context.Context, post *domain.Post) error {
	if post.CommunityID != nil && strings.TrimSpace(*post.CommunityID) != "" {
		community, err := s.communityRepo.GetCommunityByIDOrSlug(ctx, *post.CommunityID, post.AuthorID)
		if err != nil {
			return err
		}
		if !community.CanPublish {
			return domain.ErrCommunityForbidden
		}
		post.CommunityID = &community.ID
	}
	post.Content = strings.TrimSpace(post.Content)
	if post.Title != nil {
		title := strings.TrimSpace(*post.Title)
		if title == "" {
			post.Title = nil
		} else {
			post.Title = &title
		}
	}
	if post.HeaderImageURL != nil {
		imageURL := strings.TrimSpace(*post.HeaderImageURL)
		if imageURL == "" {
			post.HeaderImageURL = nil
		} else {
			post.HeaderImageURL = &imageURL
		}
	}

	hasTitle := post.Title != nil && *post.Title != ""
	hasContent := post.Content != ""
	hasImage := post.HeaderImageURL != nil && *post.HeaderImageURL != ""

	if !hasTitle && !hasContent && !hasImage {
		return errors.New("post must have a title, content or image")
	}
	if err := validPostImage(post.HeaderImageURL, post.AuthorID); err != nil {
		return err
	}
	// longContent también se muestra (detalle del post): antes no pasaba por el filtro y servía para saltearlo.
	if err := s.moderate(ctx, titleText(post.Title), post.Content, deref(post.LongContent)); err != nil {
		return err
	}
	return s.postRepo.CreatePost(ctx, post)
}

func (s *postService) GetCommunityAnnouncements(ctx context.Context, communityID string, limit, offset int) ([]domain.Post, int, error) {
	if limit <= 0 {
		limit = 10
	}
	if limit > 50 {
		limit = 50
	}
	if offset < 0 {
		return nil, 0, errors.New("offset must be non-negative")
	}
	community, err := s.communityRepo.GetCommunityByIDOrSlug(ctx, strings.TrimSpace(communityID), "")
	if err != nil {
		return nil, 0, err
	}
	return s.postRepo.GetCommunityPosts(ctx, community.ID, limit, offset)
}

func (s *postService) CreateCommunityAnnouncement(ctx context.Context, communityID, authorID string, post *domain.Post) (*domain.Post, error) {
	community, err := s.communityRepo.GetCommunityByIDOrSlug(ctx, strings.TrimSpace(communityID), authorID)
	if err != nil {
		return nil, err
	}
	if !community.CanPublish {
		return nil, domain.ErrCommunityForbidden
	}

	post.AuthorID = authorID
	post.CommunityID = &community.ID
	post.Content = strings.TrimSpace(post.Content)
	if post.Title != nil {
		title := strings.TrimSpace(*post.Title)
		if title == "" {
			post.Title = nil
		} else {
			post.Title = &title
		}
		if post.Title != nil && len([]rune(*post.Title)) > 120 {
			return nil, errors.New("announcement title cannot exceed 120 characters")
		}
	}
	if post.HeaderImageURL != nil {
		imageURL := strings.TrimSpace(*post.HeaderImageURL)
		if imageURL == "" {
			post.HeaderImageURL = nil
		} else {
			post.HeaderImageURL = &imageURL
		}
	}
	hasAnnouncementTitle := post.Title != nil && *post.Title != ""
	hasAnnouncementContent := post.Content != ""
	hasAnnouncementImage := post.HeaderImageURL != nil && *post.HeaderImageURL != ""

	if !hasAnnouncementTitle && !hasAnnouncementContent && !hasAnnouncementImage {
		return nil, errors.New("announcement must have a title, content or image")
	}
	if len([]rune(post.Content)) > 2000 {
		return nil, errors.New("announcement content cannot exceed 2000 characters")
	}
	if err := validPostImage(post.HeaderImageURL, authorID); err != nil {
		return nil, err
	}
	if err := s.moderate(ctx, titleText(post.Title), post.Content, deref(post.LongContent)); err != nil {
		return nil, err
	}
	if err := s.postRepo.CreatePost(ctx, post); err != nil {
		return nil, err
	}
	created, err := s.postRepo.GetPostByID(ctx, post.ID, authorID)
	if err != nil {
		return nil, err
	}
	if s.notifications != nil {
		_ = s.notifications.NotifyCommunityAnnouncement(ctx, authorID, community.ID, created.ID)
	}
	return created, nil
}

// DeletePost borra un post de userID. Solo su autor lo puede borrar (también los del muro de una comunidad).
func (s *postService) DeletePost(ctx context.Context, postID, userID string) (string, error) {
	if strings.TrimSpace(postID) == "" {
		return "", domain.ErrPostNotFound
	}
	if strings.TrimSpace(userID) == "" {
		return "", domain.ErrNotPostAuthor
	}
	return s.postRepo.DeletePost(ctx, postID, userID)
}
