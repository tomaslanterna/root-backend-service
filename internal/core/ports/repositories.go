package ports

import (
	"context"
	"time"

	"root-backend-service/internal/core/domain"
)

type UserRepository interface {
	GetUserByEmail(ctx context.Context, email string) (*domain.User, error)
	GetUserByUsername(ctx context.Context, username string) (*domain.User, error)
	GetUserByID(ctx context.Context, id string) (*domain.User, error)
	CreateUser(ctx context.Context, user *domain.User) error
	AddFollower(ctx context.Context, followerID, followedID string) error
	RemoveFollower(ctx context.Context, followerID, followedID string) error
	ListFollowers(ctx context.Context, userID, viewerID string, limit, offset int) ([]domain.FollowListUser, int, error)
	ListFollowing(ctx context.Context, userID, viewerID string, limit, offset int) ([]domain.FollowListUser, int, error)
	SearchUsers(ctx context.Context, query string, currentUserID string) ([]domain.User, error)
	UpdateUser(ctx context.Context, user *domain.User) error
	UpdateAvatar(ctx context.Context, userID, avatar string) error
	GetInterests(ctx context.Context, userID string) (genres []string, answered bool, err error)
	SetInterests(ctx context.Context, userID string, genres []string) error
	SetPrivate(ctx context.Context, userID string, isPrivate bool) error
	// CountUserPosts cuenta los posts del perfil (los mismos que lista PostRepository.GetUserPosts).
	CountUserPosts(ctx context.Context, userID string) (int, error)
	CreateFollowRequest(ctx context.Context, requesterID, targetID string) error
	DeleteFollowRequest(ctx context.Context, requesterID, targetID string) (bool, error)
	HasFollowRequest(ctx context.Context, requesterID, targetID string) (bool, error)
	ListFollowRequests(ctx context.Context, targetID string) ([]domain.FollowListUser, error)
	// AcceptTerms registra que aceptó la versión indicada de los Términos (no pisa una aceptación de esa misma versión).
	AcceptTerms(ctx context.Context, userID, version string) error
}

type KycRepository interface {
	CreateSession(ctx context.Context, session *domain.KycSession) error
	GetSessionByID(ctx context.Context, id string) (*domain.KycSession, error)
	// UpdateSession guarda la sesión solo si en la base sigue en alguno de los estados de from; si no, devuelve
	// domain.ErrKycSessionChanged y no toca nada. Una foto vacía no borra la que ya estaba.
	UpdateSession(ctx context.Context, session *domain.KycSession, from ...string) error
	GetLastSessionByUserID(ctx context.Context, userID string) (*domain.KycSession, error)
	// ApproveSession aprueba una sesión en PROCESSING y verifica la cuenta en la misma transacción, con los datos del
	// documento. ErrKycIdentityChanged: el perfil ya no tiene los datos registered con los que se analizó.
	// ErrKycDocumentInUse: ese documento ya verificó otra cuenta.
	ApproveSession(ctx context.Context, session *domain.KycSession, registered, document domain.KycIdentity) error
	// CountFailedSessions cuenta las verificaciones que no se aprobaron desde since.
	CountFailedSessions(ctx context.Context, userID string, since time.Time) (int, error)
}

type ChatRepository interface {
	CreateChat(ctx context.Context, chat *domain.Chat) error
	GetChatByID(ctx context.Context, id string) (*domain.Chat, error)
	UpdateLastMessage(ctx context.Context, chatID string, lastMessage string) error
	AddParticipant(ctx context.Context, participant *domain.ChatParticipant) error
	GetUserChats(ctx context.Context, userID string) ([]domain.Chat, error)
	GetDirectChatBetweenUsers(ctx context.Context, user1ID, user2ID string) (*domain.Chat, error)
	// CreateDirectChat crea el chat directo con los dos participantes de forma atómica, o devuelve el id del existente.
	CreateDirectChat(ctx context.Context, chat *domain.Chat, userA, userB string) (string, error)
}

type MessageRepository interface {
	InitSchema(ctx context.Context) error
	CreateMessage(ctx context.Context, msg *domain.Message) error
	GetMessagesByChatID(ctx context.Context, chatID, afterTimestamp, currentUserID string) ([]domain.Message, error)
	MarkMessagesRead(ctx context.Context, chatID, currentUserID string) error
	AcknowledgeMessages(ctx context.Context, chatID, userID string, messageIDs []string, read bool) error
}

// TransferDisputeRepository guarda las disputas (B10). Hay una sola abierta por transferencia.
type TransferDisputeRepository interface {
	// OpenDispute pasa la transferencia de TICKET_SENT a DISPUTED (si es de ese comprador y no venció auto_complete_at)
	// y guarda la disputa, todo junto. Si la transferencia ya no está así devuelve domain.ErrTransferInvalidTransition.
	OpenDispute(ctx context.Context, d domain.TransferDispute, now time.Time) (*domain.TransferDispute, error)
	// GetLatestDispute: la última disputa de la transferencia. domain.ErrDisputeNotFound si no tiene.
	GetLatestDispute(ctx context.Context, transferID string) (*domain.TransferDispute, error)
	// ReplyDispute guarda la respuesta del vendedor si la disputa sigue abierta, sin respuesta y en plazo.
	ReplyDispute(ctx context.Context, disputeID, reply string, evidence []string, now time.Time) (bool, error)
	// ResolveDispute anota la decisión si la disputa sigue abierta.
	ResolveDispute(ctx context.Context, disputeID, resolution, note, resolvedBy string, now time.Time) (bool, error)
	// ListDisputeCases: las disputas abiertas (open) o resueltas, con su transferencia, las más viejas primero si están
	// abiertas y las más nuevas primero si no.
	ListDisputeCases(ctx context.Context, open bool, limit int) ([]domain.TransferDisputeCase, error)
}

type TransferRepository interface {
	// CreatePublished guarda una transferencia nueva si el vendedor tiene menos de maxOpen sin cerrar en ese evento
	// (con un lock por vendedor y evento, así dos publicaciones a la vez no pasan el tope). false: llegó al tope.
	// Si la transferencia trae ProofOrderKey, en la misma transacción (con lock por compra) respeta también el tope
	// por comprobante (domain.CheckProofQuantity): si no quedan entradas devuelve ese *domain.TransferPublishError.
	CreatePublished(ctx context.Context, transfer *domain.Transfer, maxOpen int) (bool, error)
	GetTransferByID(ctx context.Context, id string) (*domain.Transfer, error)
	// UpdateStatus cambia el estado solo si la transferencia está en alguno de `from`; false si no cambió nada.
	UpdateStatus(ctx context.Context, transferID string, from []domain.TransferStatus, status domain.TransferStatus, ticketURL *string) (bool, error)
	// Reserve reserva la transferencia para buyerID hasta `until`, si está disponible o su reserva venció (antes de
	// `now`) y no es del mismo vendedor. Si buyerID ya tenía el chat con el vendedor lo mantiene; si no, pone chatID.
	// Devuelve la transferencia como quedó, o nil si otro la reservó antes.
	Reserve(ctx context.Context, transferID, buyerID, chatID string, until, now time.Time) (*domain.Transfer, error)
	// ReleaseReservation vuelve la transferencia a AVAILABLE si sigue reservada para buyerID; false si no cambió nada.
	ReleaseReservation(ctx context.Context, transferID, buyerID string) (bool, error)
	// SetMarketplaceFee guarda la comisión de root del último checkout creado.
	SetMarketplaceFee(ctx context.Context, transferID string, fee float64) error
	// MarkPaid pasa a PAID una transferencia reservada (o con pago pendiente) para buyerID y fija el plazo de entrega.
	// false si ya no estaba así.
	MarkPaid(ctx context.Context, transferID, buyerID string, deliveryDueAt time.Time) (bool, error)
	// MarkTicketSent pasa a TICKET_SENT una transferencia paga de sellerID, con la clave de la entrada (nil si se
	// transfirió en la ticketera) y cuándo se completa sola. false si ya no estaba paga.
	MarkTicketSent(ctx context.Context, transferID, sellerID string, ticketKey *string, autoCompleteAt time.Time) (bool, error)
	// Trabajos programados (B9). Los que cambian estado toman de a `limit` filas con FOR UPDATE SKIP LOCKED y devuelven
	// las transferencias ya cambiadas.
	// ReleaseExpiredReservations vuelve a AVAILABLE las reservas vencidas antes de `before`.
	ReleaseExpiredReservations(ctx context.Context, before time.Time, limit int) ([]domain.Transfer, error)
	// ListOverdueDeliveries: ids de las transferencias pagas cuyo plazo de entrega venció antes de `now`.
	ListOverdueDeliveries(ctx context.Context, now time.Time, limit int) ([]string, error)
	// ListDeliveriesDueSoon: las pagas sin entregar cuyo plazo vence entre now y before, pagadas antes de paidBefore
	// (updated_at: después del pago no cambia hasta la entrega).
	ListDeliveriesDueSoon(ctx context.Context, now, before, paidBefore time.Time, limit int) ([]domain.Transfer, error)
	// CompleteDue pasa a COMPLETED las entradas enviadas cuyo auto_complete_at venció (las disputadas no).
	CompleteDue(ctx context.Context, now time.Time, limit int) ([]domain.Transfer, error)
	// ListReconcileCandidates: transferencias cobrables (con cargo de servicio) que cambiaron desde `since`.
	ListReconcileCandidates(ctx context.Context, since time.Time, limit int) ([]domain.Transfer, error)
	// MarkPaymentPending pasa a PAYMENT_PENDING una transferencia reservada para buyerID (pago en efectivo iniciado).
	MarkPaymentPending(ctx context.Context, transferID, buyerID string) (bool, error)
	// ReleasePendingPayment vuelve a AVAILABLE una transferencia con el pago en efectivo de buyerID rechazado o vencido.
	ReleasePendingPayment(ctx context.Context, transferID, buyerID string) (bool, error)
	// GetTransfers lista las disponibles y las de viewerID (vendedor o comprador).
	GetTransfers(ctx context.Context, status *string, viewerID string) ([]domain.Transfer, error)
}

// EventGeofenceReader es opcional para un EventRepository: lee solo la ubicación y el radio de una fiesta.
// SyncSteps se llama cada ~5 s por persona que baila; sin esto usa GetEventByID, que además cuenta RSVPs,
// arma el embed de afters y hace una segunda consulta. Devuelve sql.ErrNoRows si el id no existe.
type EventGeofenceReader interface {
	GetEventGeofence(ctx context.Context, eventID string) (*domain.Event, error)
}

type EventRepository interface {
	GetFeaturedEvents(ctx context.Context, country string) ([]domain.Event, error)
	GetEvents(ctx context.Context, filter domain.EventFilter, currentUserID string) ([]domain.Event, int, error)
	// GetEventZones devuelve las zonas de un país con eventos próximos, de la que más tiene a la que menos; nunca nil.
	GetEventZones(ctx context.Context, country string) ([]domain.EventZone, error)
	// GetUserRSVPs devuelve la respuesta de userID ("going"/"not_going") para esos eventos, por id de evento.
	// Los eventos sin respuesta no aparecen. Es la parte personal del listado cacheado (userRsvp).
	GetUserRSVPs(ctx context.Context, userID string, eventIDs []string) (map[string]string, error)
	GetEventByID(ctx context.Context, id string, currentUserID string) (*domain.Event, error)
	RSVPEvent(ctx context.Context, userID, eventID, status string) (goingCount int, notGoingCount int, userRsvp string, err error)
	// ClearRSVP quita la respuesta de la persona (ni "voy" ni "no voy"). Es idempotente; sql.ErrNoRows si el evento no existe.
	ClearRSVP(ctx context.Context, userID, eventID string) (goingCount int, notGoingCount int, err error)
	SearchEvents(ctx context.Context, query string) ([]domain.Event, error)
	GetUserEvents(ctx context.Context, username string) ([]domain.Event, error)
	GetFollowedGoingAttendees(ctx context.Context, eventID string, currentUserID string, limit, offset int) ([]domain.Attendee, int, error)
	GetEventComments(ctx context.Context, eventID, viewerID string, limit, offset int) ([]domain.EventComment, int, error)
	CreateEventComment(ctx context.Context, eventID string, authorID string, content string) (*domain.EventComment, error)
	GetPendingSurveys(ctx context.Context, userID string) ([]domain.Event, error)
	UpdateEventTicketInfo(ctx context.Context, id string, tiers []domain.TicketTier, source *string) error
	GetLiveEventStatus(ctx context.Context, userID string, lat, lng float64) (*domain.Event, int, error)
	BulkCreateEvents(ctx context.Context, events []domain.Event) error
	UpdateEventBanner(ctx context.Context, id string, banner string) error
	InitSchema(ctx context.Context) error
}

type ArtistRepository interface {
	GetEventLineup(ctx context.Context, eventID string) ([]domain.EventArtist, error)
	InitSchema(ctx context.Context) error
}

type PostRepository interface {
	GetGlobalPosts(ctx context.Context, viewerID string, limit, offset int) ([]domain.Post, error)
	GetFeaturedPosts(ctx context.Context, viewerID string, limit, offset int) ([]domain.Post, error)
	GetFollowingPosts(ctx context.Context, userID string, limit, offset int) ([]domain.Post, error)
	GetUserPosts(ctx context.Context, authorID string, limit, offset int) ([]domain.Post, error)
	GetPostByID(ctx context.Context, id string, currentUserID string) (*domain.Post, error)
	GetCommunityPosts(ctx context.Context, communityID string, limit, offset int) ([]domain.Post, int, error)
	CreatePost(ctx context.Context, post *domain.Post) error
	ToggleLike(ctx context.Context, postID, userID string) (liked bool, count int, err error)
	// DeletePost borra el post de authorID con sus comentarios, likes y reacciones, y devuelve la imagen que tenía
	// (clave de S3 o URL; "" si no tenía). domain.ErrPostNotFound si no existe y domain.ErrNotPostAuthor si es de otro.
	DeletePost(ctx context.Context, postID, authorID string) (image string, err error)

	// Comments
	GetPostComments(ctx context.Context, postID, viewerID string, limit, offset int) ([]domain.EventComment, int, error)
	CreatePostComment(ctx context.Context, postID string, authorID string, content string) (*domain.EventComment, error)
}

type CommunityRepository interface {
	SetMuted(ctx context.Context, communityID, userID string, muted bool) error
	MarkRead(ctx context.Context, communityID, userID, postID string) error
	SetPinned(ctx context.Context, communityID, postID string, pinned bool) error
	CreateReport(ctx context.Context, communityID, userID string, input domain.CommunityReportInput) (string, error)
	GetReports(ctx context.Context, communityID string, limit, offset int) ([]domain.CommunityReport, int, error)
	ReviewReport(ctx context.Context, communityID, userID, reportID, status string) error
	InitSchema(ctx context.Context) error
	GetCommunities(ctx context.Context, filter domain.CommunityFilter, currentUserID string) ([]domain.Community, int, error)
	GetCommunityByIDOrSlug(ctx context.Context, identifier string, currentUserID string) (*domain.Community, error)
	// CreateCommunity crea la comunidad con ownerID como dueño y primer miembro. Solo RRPP o ADMIN (si no, ErrCommunityForbidden).
	CreateCommunity(ctx context.Context, ownerID string, input domain.CreateCommunityInput) (communityID string, err error)
	JoinCommunity(ctx context.Context, communityID, userID string) (membersCount int, err error)
	LeaveCommunity(ctx context.Context, communityID, userID string) (membersCount int, err error)
	GetUserCommunities(ctx context.Context, username, currentUserID string) ([]domain.Community, error)
	GetCurrentUserCommunities(ctx context.Context, userID string) ([]domain.Community, error)
	CanPublish(ctx context.Context, communityID, userID string) (exists bool, allowed bool, err error)
	// SetCommunityCover guarda la portada (clave de S3, o "" para quitarla) de una comunidad activa por su id.
	SetCommunityCover(ctx context.Context, communityID, coverKey string) error
	GetChatSettings(ctx context.Context, communityID string) (*domain.CommunityChatSettings, error)
	UpdateChatSettings(ctx context.Context, communityID, userID, mode string) (*domain.CommunityChatSettings, error)
	GetCommunityMessages(ctx context.Context, communityID string, limit int, before string) ([]domain.CommunityChatMessage, error)
	SendCommunityMessage(ctx context.Context, communityID, senderID, content string) (*domain.CommunityChatMessage, error)
	ToggleMessageReaction(ctx context.Context, communityID, messageID, userID, emoji string) ([]domain.CommunityChatReaction, error)
	GetCommunityMembers(ctx context.Context, communityID string, limit, offset int, query string) ([]domain.CommunityMember, int, error)
	KickCommunityMember(ctx context.Context, communityID, targetUserID string) (remainingCount int, err error)
	GetPromotedEvents(ctx context.Context, communityID string) ([]domain.Event, error)
	UpdatePromotedEvents(ctx context.Context, communityID string, eventIDs []string) ([]domain.Event, error)
	GetActiveCommunityMemberIDs(ctx context.Context, communityID string) ([]string, error)
}

// DanceRecoveryRepository: llegada diferida y puesta al día después de la fiesta (ver ReportDanceArrivalRequest).
// Aparte de DanceRepository para no obligar a todos los dobles de test a implementarla.
type DanceRecoveryRepository interface {
	// ReportArrival valida la lectura (RSVP "voy", horario y geocerca de la fiesta a esa hora) y registra la asistencia
	// con esa hora, o la adelanta si ya existía. Crea la sesión de baile si falta. ErrDanceArrivalRejected si no pasa.
	ReportArrival(ctx context.Context, userID string, req ReportDanceArrivalRequest) (*domain.DanceArrival, error)
	ListPendingCatchUps(ctx context.Context, userID string, maxAge time.Duration) ([]DanceCatchUp, error)
	// CatchUpSteps: ErrDanceCatchUpNotAllowed si no hay asistencia, la fiesta sigue o pasó maxAge desde el fin.
	CatchUpSteps(ctx context.Context, userID string, req DanceCatchUpRequest, maxAge time.Duration) (int, error)
	// PruneStepReports borra lo leído hace más de maxAge (dance_step_reports).
	PruneStepReports(ctx context.Context, maxAge time.Duration) error
}

type DanceRepository interface {
	InitSchema(ctx context.Context) error
	SaveDanceSession(ctx context.Context, session *domain.DanceSession) error
	CreatePermanentCrew(ctx context.Context, creatorID string, req CreateCrewRequest) (map[string]interface{}, error)
	JoinPermanentCrew(ctx context.Context, userID, codeOrID string) (map[string]interface{}, error)
	JoinPublicCrew(ctx context.Context, userID, squadID string) (map[string]interface{}, error)
	SetCrewVisibility(ctx context.Context, squadID, userID string, isPublic bool) error
	DeleteCrew(ctx context.Context, squadID, userID string) error
	AddCrewMembers(ctx context.Context, squadID string, memberIDs []string, actorUserID string) (map[string]interface{}, error)
	RemoveCrewMember(ctx context.Context, squadID, userID, actorUserID string) error
	CanViewCrew(ctx context.Context, squadID, viewerID string) (bool, error)
	AddCrewEvent(ctx context.Context, squadID, eventID, userID string) error
	GetCrewLeaderboardAllTime(ctx context.Context, squadID string) ([]map[string]interface{}, error)
	GetCrewLeaderboardByEvent(ctx context.Context, squadID, eventID string) ([]map[string]interface{}, error)
	// CountCrewNightsWithSteps cuenta los eventos en los que la crew sumó pasos, con el mismo criterio que el ranking.
	CountCrewNightsWithSteps(ctx context.Context, squadID string) (int, error)
	GetUserCrews(ctx context.Context, userID string) ([]map[string]interface{}, error)
	GetAllCrews(ctx context.Context) ([]map[string]interface{}, error)
	GetUserDanceSessions(ctx context.Context, userID string) ([]map[string]interface{}, error)
	GetCrewByID(ctx context.Context, squadID string) (map[string]interface{}, error)
	IsCrewMember(ctx context.Context, squadID, userID string) (bool, error)
	RegenerateCrewInviteCode(ctx context.Context, squadID, userID string) (string, error)
	GetCrewInvitePreview(ctx context.Context, inviteCode, viewerID string) (map[string]interface{}, error)
	GetCrewEvents(ctx context.Context, squadID string) ([]map[string]interface{}, error)
	// GetEventLiveRanking trae a todos los que tienen la cuenta activa, con "isPrivate" en cada uno: el servicio filtra
	// según quién mira (RankingViewer) y saca ese dato.
	GetEventLiveRanking(ctx context.Context, eventID string) (map[string]interface{}, error)
	// RankingViewer: a quiénes sigue y con quiénes tiene un bloqueo (en cualquier sentido).
	RankingViewer(ctx context.Context, viewerID string) (following, blocked []string, err error)
}

// CommunityWallRepository guarda el muro de las comunidades (ver domain/community_wall.go).
// Los métodos sobre una publicación devuelven domain.ErrCommunityTargetNotFound si no es de esa comunidad,
// está oculta o hay un bloqueo entre quien mira y quien la escribió.
type CommunityWallRepository interface {
	ListWallPosts(ctx context.Context, communityID, viewerID string, limit, offset int) ([]domain.WallPost, int, error)
	GetWallPost(ctx context.Context, communityID, postID, viewerID string) (*domain.WallPost, error)
	// CreateWallPost guarda el texto como anuncio (announcement=true) o como publicación de un miembro y devuelve su id.
	CreateWallPost(ctx context.Context, communityID, authorID, content string, announcement bool) (string, error)
	ToggleWallLike(ctx context.Context, communityID, postID, userID string) (liked bool, count int, err error)
	ToggleWallReaction(ctx context.Context, communityID, postID, userID, emoji string) ([]domain.WallReaction, error)
	// ListWallComments devuelve los comentarios del más viejo al más nuevo, sin los de personas bloqueadas.
	ListWallComments(ctx context.Context, communityID, postID, viewerID string, limit, offset int) ([]domain.EventComment, int, error)
	CreateWallComment(ctx context.Context, communityID, postID, authorID, content string) (*domain.EventComment, error)
}
