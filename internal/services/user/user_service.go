package user

import (
	"time"
	"fmt"
	"database/sql"
	"context"
	"errors"
	"strings"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

type userService struct {
	userRepo      ports.UserRepository
	notifications ports.NotificationPublisher
	blocks        ports.BlockRepository
	moderator     ports.ContentModerationService
}

// UseBlocks hace que seguir y ver perfiles respeten los bloqueos entre usuarios.
func UseBlocks(service ports.UserService, blocks ports.BlockRepository) {
	if s, ok := service.(*userService); ok {
		s.blocks = blocks
	}
}

// UseModerator revisa el nombre y la bio del perfil con el moderador de contenido antes de guardarlo.
func UseModerator(service ports.UserService, moderator ports.ContentModerationService) {
	if s, ok := service.(*userService); ok {
		s.moderator = moderator
	}
}

// BlockState dice si viewerID bloqueó a targetID y si targetID bloqueó a viewerID.
func (s *userService) BlockState(ctx context.Context, viewerID, targetID string) (bool, bool, error) {
	if s.blocks == nil || viewerID == "" || targetID == "" || viewerID == targetID {
		return false, false, nil
	}
	return s.blocks.BlockState(ctx, viewerID, targetID)
}

func (s *userService) blockedEitherWay(ctx context.Context, viewerID, targetID string) (bool, error) {
	byViewer, byTarget, err := s.BlockState(ctx, viewerID, targetID)
	return byViewer || byTarget, err
}

// AcceptTerms registra la aceptación de la versión vigente de los Términos y la Política de privacidad.
func (s *userService) AcceptTerms(ctx context.Context, userID string) error {
	return s.userRepo.AcceptTerms(ctx, userID, domain.CurrentTermsVersion)
}

func NewUserService(userRepo ports.UserRepository, publishers ...ports.NotificationPublisher) ports.UserService {
	service := &userService{userRepo: userRepo}
	if len(publishers) > 0 {
		service.notifications = publishers[0]
	}
	return service
}

func (s *userService) GetUserByUsername(ctx context.Context, targetUsername string, currentUserID string) (*domain.User, bool, error) {
	user, err := s.userRepo.GetUserByUsername(ctx, targetUsername)
	if err != nil {
		return nil, false, err
	}

	isFollowing := false
	if currentUserID != "" {
		for _, followerID := range user.Followers {
			if followerID == currentUserID {
				isFollowing = true
				break
			}
		}
	}

	return user, isFollowing, nil
}

func (s *userService) FollowUser(ctx context.Context, currentUserID, targetUsername string) (string, error) {
	targetUser, err := s.userRepo.GetUserByUsername(ctx, targetUsername)
	if err != nil {
		return "", err
	}

	if targetUser.ID == currentUserID {
		return "", errors.New("you cannot follow yourself")
	}
	if blocked, err := s.blockedEitherWay(ctx, currentUserID, targetUser.ID); err != nil {
		return "", err
	} else if blocked {
		return "", domain.ErrBlocked
	}

	// Perfil privado: se manda una solicitud que la persona acepta o rechaza.
	if targetUser.IsPrivate && !contains(targetUser.Followers, currentUserID) {
		if err := s.userRepo.CreateFollowRequest(ctx, currentUserID, targetUser.ID); err != nil {
			return "", err
		}
		// Aviso (centro + push) al dueño. La dedupe_key evita repetirlo si cancela y vuelve a pedir.
		if s.notifications != nil {
			_ = s.notifications.NotifyFollowRequest(ctx, currentUserID, targetUser.ID)
		}
		return domain.FollowStatusRequested, nil
	}

	if err := s.userRepo.AddFollower(ctx, currentUserID, targetUser.ID); err != nil {
		return "", err
	}
	if s.notifications != nil {
		_ = s.notifications.NotifyFollow(ctx, currentUserID, targetUser.ID)
	}
	return domain.FollowStatusFollowing, nil
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// FollowStatus: si quien mira sigue al perfil, tiene una solicitud pendiente o ninguna de las dos.
func (s *userService) FollowStatus(ctx context.Context, viewerID string, target *domain.User) (string, error) {
	if viewerID == "" || target == nil || viewerID == target.ID {
		return domain.FollowStatusNone, nil
	}
	if contains(target.Followers, viewerID) {
		return domain.FollowStatusFollowing, nil
	}
	if !target.IsPrivate {
		return domain.FollowStatusNone, nil
	}
	pending, err := s.userRepo.HasFollowRequest(ctx, viewerID, target.ID)
	if err != nil {
		return "", err
	}
	if pending {
		return domain.FollowStatusRequested, nil
	}
	return domain.FollowStatusNone, nil
}

// CanViewProfile: los perfiles públicos los ve cualquiera; los privados, su dueño y sus seguidores.
// Con un bloqueo de por medio nadie ve el contenido: si el perfil bloqueó a quien mira, el perfil "no existe".
func (s *userService) CanViewProfile(ctx context.Context, viewerID, targetUsername string) (*domain.User, bool, error) {
	target, err := s.userRepo.GetUserByUsername(ctx, targetUsername)
	if err != nil {
		return nil, false, err
	}
	blockedByViewer, blockedViewer, err := s.BlockState(ctx, viewerID, target.ID)
	if err != nil {
		return nil, false, err
	}
	if blockedViewer {
		return nil, false, domain.ErrUserNotFound
	}
	if blockedByViewer {
		return target, false, nil
	}
	if !target.IsPrivate || viewerID == target.ID || contains(target.Followers, viewerID) {
		return target, true, nil
	}
	return target, false, nil
}

// PostsCount cuenta los posts del perfil para la cabecera (los mismos que muestra la grilla).
func (s *userService) PostsCount(ctx context.Context, userID string) (int, error) {
	return s.userRepo.CountUserPosts(ctx, userID)
}

// SetPrivacy cambia el perfil entre público y privado. Al volverlo público, las solicitudes pendientes
// pasan a ser seguidores (ya no hay nada que aprobar). A propósito no se notifica a esas personas: nadie
// aceptó su solicitud (decir "aceptó" sería falso), puede ser una tanda grande de avisos de golpe y les
// avisaría a quienes el dueño estaba ignorando. Se enteran al entrar al perfil, que ya es público.
func (s *userService) SetPrivacy(ctx context.Context, userID string, isPrivate bool) error {
	if err := s.userRepo.SetPrivate(ctx, userID, isPrivate); err != nil {
		return err
	}
	if isPrivate {
		return nil
	}
	pending, err := s.userRepo.ListFollowRequests(ctx, userID)
	if err != nil {
		return err
	}
	for _, requester := range pending {
		if err := s.userRepo.AddFollower(ctx, requester.ID, userID); err != nil {
			return err
		}
		if _, err := s.userRepo.DeleteFollowRequest(ctx, requester.ID, userID); err != nil {
			return err
		}
	}
	return nil
}

// ListFollowRequests: quienes pidieron seguir a userID.
func (s *userService) ListFollowRequests(ctx context.Context, userID string) ([]domain.FollowListUser, error) {
	return s.userRepo.ListFollowRequests(ctx, userID)
}

// AcceptFollowRequest convierte la solicitud de requesterUsername en seguimiento.
func (s *userService) AcceptFollowRequest(ctx context.Context, userID, requesterUsername string) error {
	requester, err := s.userRepo.GetUserByUsername(ctx, requesterUsername)
	if err != nil {
		return err
	}
	existed, err := s.userRepo.DeleteFollowRequest(ctx, requester.ID, userID)
	if err != nil {
		return err
	}
	if !existed {
		return domain.ErrFollowRequestNotFound
	}
	if err := s.userRepo.AddFollower(ctx, requester.ID, userID); err != nil {
		return err
	}
	// Aviso a quien pidió (el repositorio no notifica si hay un bloqueo de por medio).
	if s.notifications != nil {
		_ = s.notifications.NotifyFollowAccepted(ctx, userID, requester.ID)
	}
	return nil
}

// RejectFollowRequest borra la solicitud de requesterUsername sin seguir.
func (s *userService) RejectFollowRequest(ctx context.Context, userID, requesterUsername string) error {
	requester, err := s.userRepo.GetUserByUsername(ctx, requesterUsername)
	if err != nil {
		return err
	}
	existed, err := s.userRepo.DeleteFollowRequest(ctx, requester.ID, userID)
	if err != nil {
		return err
	}
	if !existed {
		return domain.ErrFollowRequestNotFound
	}
	return nil
}

func (s *userService) UnfollowUser(ctx context.Context, currentUserID, targetUsername string) error {
	targetUser, err := s.userRepo.GetUserByUsername(ctx, targetUsername)
	if err != nil {
		return err
	}

	if targetUser.ID == currentUserID {
		return errors.New("you cannot unfollow yourself")
	}

	// Dejar de seguir también cancela una solicitud pendiente.
	if _, err := s.userRepo.DeleteFollowRequest(ctx, currentUserID, targetUser.ID); err != nil {
		return err
	}
	return s.userRepo.RemoveFollower(ctx, currentUserID, targetUser.ID)
}

// GetFollowers lista quienes siguen a targetUsername.
func (s *userService) GetFollowers(ctx context.Context, targetUsername, viewerID string, limit, offset int) ([]domain.FollowListUser, int, error) {
	target, err := s.userRepo.GetUserByUsername(ctx, targetUsername)
	if err != nil {
		return nil, 0, err
	}
	return s.userRepo.ListFollowers(ctx, target.ID, viewerID, limit, offset)
}

// GetFollowing lista a quienes sigue targetUsername.
func (s *userService) GetFollowing(ctx context.Context, targetUsername, viewerID string, limit, offset int) ([]domain.FollowListUser, int, error) {
	target, err := s.userRepo.GetUserByUsername(ctx, targetUsername)
	if err != nil {
		return nil, 0, err
	}
	return s.userRepo.ListFollowing(ctx, target.ID, viewerID, limit, offset)
}

// GetInterests devuelve los intereses musicales y si ya respondió la pregunta.
func (s *userService) GetInterests(ctx context.Context, userID string) ([]string, bool, error) {
	return s.userRepo.GetInterests(ctx, userID)
}

// SetInterests valida y guarda los intereses musicales; devuelve la lista guardada (nombres canónicos).
func (s *userService) SetInterests(ctx context.Context, userID string, genres []string) ([]string, error) {
	clean, err := domain.NormalizeInterests(genres)
	if err != nil {
		return nil, err
	}
	if err := s.userRepo.SetInterests(ctx, userID, clean); err != nil {
		return nil, err
	}
	return clean, nil
}

// UpdateAvatar guarda la nueva foto de perfil (URL estable o clave de S3) y devuelve el usuario actualizado.
func (s *userService) UpdateAvatar(ctx context.Context, userID, avatar string) (*domain.User, error) {
	user, err := s.userRepo.GetUserByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if err := s.userRepo.UpdateAvatar(ctx, userID, avatar); err != nil {
		return nil, err
	}
	user.AvatarURL = &avatar
	return user, nil
}

// RemoveAvatar borra la foto de perfil (avatar_url queda en NULL) y devuelve la que tenía, para que quien llama
// pueda borrar el archivo. La web muestra la inicial del nombre cuando no hay foto.
func (s *userService) RemoveAvatar(ctx context.Context, userID string) (*domain.User, string, error) {
	user, err := s.userRepo.GetUserByID(ctx, userID)
	if err != nil {
		return nil, "", err
	}
	previous := ""
	if user.AvatarURL != nil {
		previous = strings.TrimSpace(*user.AvatarURL)
	}
	if err := s.userRepo.UpdateAvatar(ctx, userID, ""); err != nil {
		return nil, "", fmt.Errorf("removing avatar: %w", err)
	}
	user.AvatarURL = nil
	return user, previous, nil
}

// lockedChange indica si el pedido cambia un dato ya cargado por otro distinto.
func lockedChange(current *string, requested string) bool {
	requested = strings.TrimSpace(requested)
	return requested != "" && current != nil && strings.TrimSpace(*current) != "" && !strings.EqualFold(strings.TrimSpace(*current), requested)
}

func (s *userService) UpdateUser(ctx context.Context, userID, name, newUsername, dob, documentID, country string, bio *string) (*domain.User, error) {
	// 1. Get current user
	user, err := s.userRepo.GetUserByID(ctx, userID)
	if err != nil {
		return nil, err
	}

	// 2. Check if new username is taken by someone else
	if newUsername != "" {
		newUsername = domain.NormalizeUsername(newUsername)
	}
	if newUsername != "" && newUsername != user.Username {
		// Antes no se validaba el formato (con "me" el perfil quedaba inaccesible) y un error de la base se tomaba
		// como "libre".
		if !domain.ValidUsername(newUsername) {
			return nil, domain.ErrInvalidUsername
		}
		existingUser, err := s.userRepo.GetUserByUsername(ctx, newUsername)
		switch {
		case err == nil && existingUser != nil:
			return nil, domain.ErrUsernameTaken
		case err != nil && !errors.Is(err, domain.ErrUserNotFound) && !errors.Is(err, sql.ErrNoRows) && err.Error() != "user not found":
			return nil, fmt.Errorf("checking username: %w", err)
		}
		user.Username = newUsername
	}

	// Con la identidad verificada, la fecha de nacimiento (control +18 de los afters), el documento y el país (los
	// que comparó el KYC) solo se pueden completar si estaban vacíos, no cambiar.
	if user.IsKycVerified {
		if lockedChange(user.Dob, dob) || lockedChange(user.DocumentID, documentID) || lockedChange(user.Country, country) {
			return nil, domain.ErrIdentityLocked
		}
	}
	// Solo se valida una fecha nueva: users.dob es texto libre y hay fechas viejas en otros formatos que la app
	// reenvía tal cual al guardar el perfil.
	if dob != "" && (user.Dob == nil || *user.Dob != dob) && !domain.ValidDob(dob, time.Now()) {
		return nil, domain.ErrInvalidDob
	}

	// 3. Update fields
	// El nombre es opcional en el pedido, pero si viene tiene que tener nombre y apellido.
	if name != "" {
		name = domain.NormalizeFullName(name)
		if !domain.IsFullName(name) {
			return nil, domain.ErrInvalidFullName
		}
		if s.moderator != nil && name != user.Name {
			if err := s.moderator.ValidateContent(ctx, name); err != nil {
				return nil, err
			}
		}
		user.Name = name
	}
	if bio != nil {
		clean, err := domain.NormalizeBio(*bio)
		if err != nil {
			return nil, err
		}
		if clean == "" {
			user.Bio = nil
		} else {
			if s.moderator != nil && (user.Bio == nil || clean != *user.Bio) {
				if err := s.moderator.ValidateContent(ctx, clean); err != nil {
					return nil, err
				}
			}
			user.Bio = &clean
		}
	}
	if dob != "" {
		user.Dob = &dob
	}
	if documentID != "" {
		user.DocumentID = &documentID
	}
	if country != "" {
		user.Country = &country
	}

	// 4. Save to DB
	if err := s.userRepo.UpdateUser(ctx, user); err != nil {
		return nil, err
	}

	return user, nil
}
