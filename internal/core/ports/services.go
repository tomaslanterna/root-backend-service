package ports

import (
	"errors"
	"context"
	"io"
	"root-backend-service/internal/core/domain"
	"time"
)

type AuthService interface {
	Login(ctx context.Context, email, password string) (string, *domain.User, error)
	// Register crea una cuenta con rol USER; termsVersion es la versión de los Términos que aceptó.
	Register(ctx context.Context, name, username, email, password, termsVersion string, dob *string, documentID *string, country *string) (*domain.User, error)
	GoogleLogin(ctx context.Context, idToken string) (string, *domain.User, error)
	// AppleLogin entra (o crea la cuenta) con Sign in with Apple.
	AppleLogin(ctx context.Context, input domain.AppleLoginInput) (string, *domain.User, error)
}

type UserService interface {
	GetUserByUsername(ctx context.Context, targetUsername string, currentUserID string) (*domain.User, bool, error)
	// FollowUser sigue al instante o, si el perfil es privado, manda una solicitud. Devuelve el estado final.
	FollowUser(ctx context.Context, currentUserID, targetUsername string) (string, error)
	FollowStatus(ctx context.Context, viewerID string, target *domain.User) (string, error)
	CanViewProfile(ctx context.Context, viewerID, targetUsername string) (*domain.User, bool, error)
	// PostsCount es la cantidad de fotos del perfil: se muestra siempre, también en uno privado que no se sigue.
	PostsCount(ctx context.Context, userID string) (int, error)
	SetPrivacy(ctx context.Context, userID string, isPrivate bool) error
	ListFollowRequests(ctx context.Context, userID string) ([]domain.FollowListUser, error)
	AcceptFollowRequest(ctx context.Context, userID, requesterUsername string) error
	RejectFollowRequest(ctx context.Context, userID, requesterUsername string) error
	UnfollowUser(ctx context.Context, currentUserID, targetUsername string) error
	GetFollowers(ctx context.Context, targetUsername, viewerID string, limit, offset int) ([]domain.FollowListUser, int, error)
	GetFollowing(ctx context.Context, targetUsername, viewerID string, limit, offset int) ([]domain.FollowListUser, int, error)
	// UpdateUser cambia solo lo que viene: un texto vacío no toca el dato. bio nil no la toca; vacía la borra.
	UpdateUser(ctx context.Context, userID, name, newUsername, dob, documentID, country string, bio *string) (*domain.User, error)
	UpdateAvatar(ctx context.Context, userID, avatar string) (*domain.User, error)
	// RemoveAvatar deja al usuario sin foto de perfil y devuelve la foto que tenía (vacía si no tenía).
	RemoveAvatar(ctx context.Context, userID string) (user *domain.User, previous string, err error)
	GetInterests(ctx context.Context, userID string) (genres []string, answered bool, err error)
	SetInterests(ctx context.Context, userID string, genres []string) ([]string, error)
	// AcceptTerms registra la aceptación de la versión vigente de los Términos.
	AcceptTerms(ctx context.Context, userID string) error
	// BlockState dice si viewerID bloqueó a targetID y si targetID bloqueó a viewerID (false, false sin sesión).
	BlockState(ctx context.Context, viewerID, targetID string) (blockedByViewer, blockedViewer bool, err error)
}

type SearchService interface {
	Search(ctx context.Context, query, searchType, country, currentUserID string) (interface{}, error)
}

type ChatService interface {
	GetMessages(ctx context.Context, chatID string, afterTimestamp string, currentUserID string) ([]domain.Message, error)
	SendMessage(ctx context.Context, chatID, currentUserID, content string, msgType domain.MessageType, clientID ...string) (*domain.Message, error)
	AcknowledgeMessages(ctx context.Context, chatID, userID string, messageIDs []string, read bool) error
	MarkMessagesRead(ctx context.Context, chatID, currentUserID string) error
	GetUserChats(ctx context.Context, userID string) ([]domain.Chat, error)
	GetOrCreateDirectChat(ctx context.Context, currentUserID, targetUserID string) (*domain.Chat, error)
	GetChatByID(ctx context.Context, chatID, currentUserID string) (*domain.Chat, error)
}

type TransferService interface {
	// PublishTransfer publica una entrada con las reglas de domain/transfer_publish.go (KYC lo valida el router).
	PublishTransfer(ctx context.Context, sellerID string, input domain.PublishTransferInput) (*domain.Transfer, error)
	GetTransfer(ctx context.Context, transferID, currentUserID string) (*domain.Transfer, error)
	UpdateTransferStatus(ctx context.Context, transferID, currentUserID string, status domain.TransferStatus, ticketURL *string) error
	// ReserveTransfer reserva la entrada para el comprador (DefaultTransferReservationTTL) y abre el chat con el
	// vendedor. Reservar de nuevo la propia reserva vigente no cambia nada.
	ReserveTransfer(ctx context.Context, transferID, buyerID string) (*domain.Transfer, error)
	GetTransfers(ctx context.Context, status *string, viewerID string) ([]domain.Transfer, error)
	// StartCheckout crea el cobro de una reserva vigente con el token del vendedor (Mercado Pago Split).
	StartCheckout(ctx context.Context, transferID, buyerID string) (*domain.TransferCheckoutResult, error)
	// DeliverTicket: el vendedor entrega la entrada paga (archivo, o nil si la transfirió en la ticketera).
	DeliverTicket(ctx context.Context, transferID, sellerID string, ticket *domain.TicketUpload) (*domain.Transfer, error)
	// ConfirmReceived: el comprador confirma que recibió la entrada → COMPLETED.
	ConfirmReceived(ctx context.Context, transferID, buyerID string) (*domain.Transfer, error)
	// RefundTransfer devuelve el pago al comprador desde la cuenta del vendedor → REFUNDED (B9 y B10). Idempotente.
	RefundTransfer(ctx context.Context, transferID, reason string, requestedBy *string) error
	// ReceivePaymentNotification guarda una notificación del webhook (ya con la firma validada) y la procesa aparte.
	// Un error es que no se pudo guardar: el webhook tiene que responder 5xx para que Mercado Pago la reintente.
	ReceivePaymentNotification(ctx context.Context, n domain.PaymentNotification) error
	// ProcessPaymentEvent consulta el pago con el token del vendedor y aplica el resultado a la transferencia.
	ProcessPaymentEvent(ctx context.Context, eventID int64) error
	// Disputas (B10).
	OpenDispute(ctx context.Context, transferID, buyerID, reason string, files []domain.TicketUpload) (*domain.TransferDispute, error)
	ReplyDispute(ctx context.Context, transferID, sellerID, reply string, files []domain.TicketUpload) (*domain.TransferDispute, error)
	GetDispute(ctx context.Context, transferID, viewerID string) (*domain.TransferDispute, error)
	// ListDisputes y ResolveDispute son del panel de ADMIN (el handler valida el rol).
	ListDisputes(ctx context.Context, open bool) ([]domain.TransferDisputeCase, error)
	ResolveDispute(ctx context.Context, transferID, adminID, resolution, note string) (*domain.TransferDispute, error)
	// Trabajos programados (B9): cada uno devuelve cuántas transferencias tocó (la conciliación, cuántas diferencias
	// encontró).
	ReleaseExpiredReservations(ctx context.Context) (int, error)
	RefundOverdueDeliveries(ctx context.Context) (int, error)
	RemindPendingDeliveries(ctx context.Context) (int, error)
	CompleteDueTransfers(ctx context.Context) (int, error)
	ReconcilePayments(ctx context.Context) (int, error)
	// RetryPaymentEvents vuelve a procesar las notificaciones pendientes (al arrancar y en el trabajo de B9).
	RetryPaymentEvents(ctx context.Context) (int, error)
}

// PaymentAccountService conecta la cuenta de Mercado Pago del vendedor (OAuth) y da su token para cobrar.
type PaymentAccountService interface {
	// StartConnect devuelve el link de autorización de Mercado Pago para ese usuario.
	StartConnect(ctx context.Context, userID string) (string, error)
	// CompleteConnect procesa el callback de OAuth (sin sesión: el usuario sale del state cifrado).
	CompleteConnect(ctx context.Context, code, state string) error
	Account(ctx context.Context, userID string) (domain.PaymentAccountView, error)
	Disconnect(ctx context.Context, userID string) error
	// SellerAccessToken devuelve el token vigente del vendedor (lo renueva si está por vencer) y el id de la cuenta.
	SellerAccessToken(ctx context.Context, userID string) (token, accountID string, err error)
	// ReportRejectedToken marca la cuenta para volver a conectar cuando la pasarela rechazó su token vigente.
	ReportRejectedToken(ctx context.Context, userID string) error
	// RefreshExpiringTokens renueva los tokens que vencen pronto (B9). Las cuentas cuyo refresh token ya no sirve quedan
	// para volver a conectar y se le avisa al vendedor.
	RefreshExpiringTokens(ctx context.Context) (refreshed, expired int, err error)
}

type EventService interface {
	GetFeaturedEvents(ctx context.Context, country string) ([]domain.Event, error)
	GetEvents(ctx context.Context, filter domain.EventFilter, currentUserID string) ([]domain.Event, int, error)
	// GetEventZones: las opciones del filtro de ubicación de un país (zonas con eventos próximos).
	GetEventZones(ctx context.Context, country string) ([]domain.EventZone, error)
	GetEventByID(ctx context.Context, id string, currentUserID string) (*domain.Event, error)
	RSVPEvent(ctx context.Context, userID, eventID, status string) (goingCount int, notGoingCount int, userRsvp string, err error)
	ClearRSVP(ctx context.Context, userID, eventID string) (goingCount int, notGoingCount int, err error)
	GetFollowedGoingAttendees(ctx context.Context, eventID string, currentUserID string, limit, offset int) ([]domain.Attendee, int, error)
	// GetEventComments lista los comentarios; con viewerID se ocultan los de personas bloqueadas.
	GetEventComments(ctx context.Context, eventID, viewerID string, limit, offset int) ([]domain.EventComment, int, error)
	CreateEventComment(ctx context.Context, eventID string, authorID string, content string) (*domain.EventComment, error)
	GetPendingSurveys(ctx context.Context, userID string) ([]domain.Event, error)
	GetUserEvents(ctx context.Context, username string) ([]domain.Event, error)
	GetLiveEventStatus(ctx context.Context, userID string, lat, lng float64) (*domain.Event, int, error)
	BulkCreateFromCSV(ctx context.Context, file io.Reader) (int, error)
	UpdateEventBanner(ctx context.Context, id string, banner string) error
}

type FeedData struct {
	Data       []domain.Post          `json:"data"`
	Pagination map[string]interface{} `json:"pagination"`
}

type PostService interface {
	GetFeeds(ctx context.Context, userID string, includeFeeds []string, pagination map[string]int) (map[string]FeedData, error)
	GetPostByID(ctx context.Context, id string, currentUserID string) (*domain.Post, error)
	GetUserPosts(ctx context.Context, authorID string, limit, offset int) ([]domain.Post, error)
	CreatePost(ctx context.Context, post *domain.Post) error
	GetCommunityAnnouncements(ctx context.Context, communityID string, limit, offset int) ([]domain.Post, int, error)
	CreateCommunityAnnouncement(ctx context.Context, communityID, authorID string, post *domain.Post) (*domain.Post, error)
	// GetPostComments lista los comentarios; con viewerID se ocultan los de personas bloqueadas.
	GetPostComments(ctx context.Context, postID, viewerID string, limit, offset int) ([]domain.EventComment, int, error)
	CreatePostComment(ctx context.Context, postID string, authorID string, content string) (*domain.EventComment, error)
	ToggleLike(ctx context.Context, postID, userID string) (liked bool, count int, err error)
	// DeletePost borra un post propio (ver PostRepository.DeletePost) y devuelve la imagen que tenía.
	DeletePost(ctx context.Context, postID, userID string) (image string, err error)
}

type CommunityService interface {
	SetMuted(ctx context.Context, communityID, userID string, muted bool) error
	MarkRead(ctx context.Context, communityID, userID, postID string) error
	SetPinned(ctx context.Context, communityID, userID, postID string, pinned bool) error
	CreateReport(ctx context.Context, communityID, userID string, input domain.CommunityReportInput) (string, error)
	GetReports(ctx context.Context, communityID, userID string, limit, offset int) ([]domain.CommunityReport, int, error)
	ReviewReport(ctx context.Context, communityID, userID, reportID, status string) error
	GetCommunities(ctx context.Context, filter domain.CommunityFilter, currentUserID string) ([]domain.Community, int, error)
	GetCommunity(ctx context.Context, identifier string, currentUserID string) (*domain.Community, error)
	CreateCommunity(ctx context.Context, ownerID string, input domain.CreateCommunityInput) (*domain.Community, error)
	// SetCommunityCover cambia (o con coverKey "" quita) la portada. Solo quien gestiona la comunidad
	// (Community.CanPublish); si no, ErrCommunityForbidden. Devuelve la comunidad actualizada.
	SetCommunityCover(ctx context.Context, identifier, userID, coverKey string) (*domain.Community, error)
	JoinCommunity(ctx context.Context, communityID, userID string) (membersCount int, err error)
	LeaveCommunity(ctx context.Context, communityID, userID string) (membersCount int, err error)
	GetUserCommunities(ctx context.Context, username, currentUserID string) ([]domain.Community, error)
	GetCurrentUserCommunities(ctx context.Context, userID string) ([]domain.Community, error)
	GetChatSettings(ctx context.Context, communityID string) (*domain.CommunityChatSettings, error)
	UpdateChatSettings(ctx context.Context, communityID, userID, mode string) (*domain.CommunityChatSettings, error)
	GetCommunityMessages(ctx context.Context, communityID, userID string, limit int, before string) ([]domain.CommunityChatMessage, error)
	SendCommunityMessage(ctx context.Context, communityID, userID, content string) (*domain.CommunityChatMessage, error)
	ToggleMessageReaction(ctx context.Context, communityID, messageID, userID, emoji string) ([]domain.CommunityChatReaction, error)
	GetCommunityMembers(ctx context.Context, communityID string, limit, offset int, query string) ([]domain.CommunityMember, int, error)
	KickCommunityMember(ctx context.Context, communityID, actorUserID, targetUserID string) (remainingCount int, err error)
	GetPromotedEvents(ctx context.Context, communityID, userID string) ([]domain.Event, error)
	UpdatePromotedEvents(ctx context.Context, communityID, userID string, eventIDs []string) ([]domain.Event, error)
}

// Topes anti-trampa para los pasos de una fiesta (ver SaveDanceSession). 240 pasos por minuto es más que
// el ritmo de alguien bailando o corriendo; 60.000 por fiesta es una noche entera sin parar.
const (
	MaxDanceStepsPerMinute  = 240
	MaxDanceStepsPerSession = 60000
)

// DanceVenueReturnMarginMeters: a quien ya llegó a la fiesta (tiene asistencia confirmada), live-status lo sigue
// dando en el lugar hasta el radio de la geocerca más este margen. Es el mismo margen que usa la app para no sacarte
// por una lectura de GPS mala (OUTSIDE_MARGIN_METERS en src/lib/venuePresence.ts): sin él, abrir la app a 222 m de
// una geocerca de 200 m te daba por afuera y no se recuperaban los pasos que el teléfono ya había contado.
const DanceVenueReturnMarginMeters = 150

// DanceArrivalLookback: cuánto antes de la confirmación por geocerca pueden empezar a contar los pasos. Quien llega
// con la app cerrada (iOS la frena con el teléfono bloqueado) recién queda confirmado cuando la abre: sin este margen
// se perdía todo lo que bailó hasta ese momento. Nunca antes del inicio de la fiesta. La app de iOS lo afina con el
// historial de movimiento (fin del último tramo en vehículo) dentro de esta ventana; Android y la web la usan entera.
const DanceArrivalLookback = 60 * time.Minute

// DanceSyncGraceAfterEnd: hasta cuánto después del fin de la fiesta (end_date, o inicio + 7 h como live-status) se
// aceptan pasos. Cubre syncs en vuelo y la puesta al día al reabrir la app; después, los pasos se rechazan.
const DanceSyncGraceAfterEnd = 2 * time.Hour

// ErrInvalidDanceSync: la sincronización trae datos imposibles (pasos negativos o enormes, coordenadas inválidas).
var ErrInvalidDanceSync = errors.New("invalid dance synchronization")

// ErrDanceEventClosed: la fiesta ya terminó (pasó el fin más DanceSyncGraceAfterEnd): los pasos no se suman.
var ErrDanceEventClosed = errors.New("dance event already closed")

// ErrDanceEventNotFound: la fiesta de la sincronización no existe.
var ErrDanceEventNotFound = errors.New("event not found")

// SyncDanceRequest es lo que manda la app: StepsCount son los pasos nuevos desde el último sync. StartTime y
// EndTime se aceptan por compatibilidad pero el servidor los ignora: usa tu llegada a la fiesta (la primera
// confirmación por geocerca) y la hora del pedido.
type SyncDanceRequest struct {
	EventID    string    `json:"eventId"`
	StepsCount int       `json:"stepsCount"`
	StartTime  time.Time `json:"startTime"`
	EndTime    time.Time `json:"endTime"`
	Lat        float64   `json:"lat"`
	Lng        float64   `json:"lng"`
}

// --- Llegada registrada por la app nativa y puesta al día después de la fiesta ---
//
// La app nativa pide live-status apenas se abre, antes de que cargue la página. Si en ese momento no hay red pero
// el GPS te pone dentro de la geocerca, guarda la lectura (hora, punto, precisión) y la manda cuando vuelve la señal
// con POST /v1/dance/arrival: el backend la valida igual que live-status (RSVP "voy", horario y geocerca), pero con
// la hora en que se tomó. Después de la fiesta, POST /v1/dance/catch-up recibe el TOTAL de pasos del sensor en tu
// ventana (no un delta): es idempotente, se puede reintentar sin duplicar.

// DanceArrivalMaxAge: cuánto después de tomada se acepta una lectura guardada sin conexión.
const DanceArrivalMaxAge = 7 * 24 * time.Hour

// DanceArrivalMaxFutureSkew: tolerancia para relojes de teléfono un poco adelantados.
const DanceArrivalMaxFutureSkew = 2 * time.Minute

// DanceArrivalMaxAccuracyMeters: una lectura con más error que esto no prueba que estabas adentro.
const DanceArrivalMaxAccuracyMeters = 250

// DanceCatchUpMaxAge: hasta cuánto después del fin de la fiesta se acepta la puesta al día. HealthKit guarda
// todo el historial; Health Connect deja leer desde 30 días antes de que se dio el permiso, y CMPedometer, 7 días. La web
// usa el mismo valor (CATCH_UP_MAX_AGE_MS).
const DanceCatchUpMaxAge = 90 * 24 * time.Hour

// DanceStepReportMaxAge: cuánto se guarda lo que leyó cada teléfono en la puesta al día (dance_step_reports).
const DanceStepReportMaxAge = 90 * 24 * time.Hour

// MaxDanceStepReportsPerParty: tope de filas por persona y fiesta en dance_step_reports (el botón "Volver a leer" se
// puede tocar muchas veces). Pasado el tope los pasos se guardan igual; solo no se anota la lectura.
const MaxDanceStepReportsPerParty = 20

// ErrDanceArrivalRejected: la lectura no te pone en la fiesta (sin RSVP "voy", fuera de horario o de la geocerca).
var ErrDanceArrivalRejected = errors.New("dance arrival rejected")

// DanceCatchUpOpensAfterEnd: la puesta al día (un TOTAL) se acepta recién cuando el sync en vivo (que suma DELTAS)
// ya cerró. Si las dos ventanas se pisaran, un delta atrasado que llegara después del total quedaría sumado encima y
// esos pasos se contarían dos veces. Las apps esperan esto más 5 min (CATCH_UP_DELAY_MS en el front).
const DanceCatchUpOpensAfterEnd = DanceSyncGraceAfterEnd

// ErrDanceCatchUpNotAllowed: no hay puesta al día posible para esa fiesta (sin asistencia o vencida).
var ErrDanceCatchUpNotAllowed = errors.New("dance catch-up not allowed")

// ErrDanceCatchUpTooEarly: la fiesta sigue o el sync en vivo todavía no cerró (fin + DanceCatchUpOpensAfterEnd). No es
// definitivo: la app tiene que reintentar más tarde (425 con Retry-After, no 409).
var ErrDanceCatchUpTooEarly = errors.New("dance catch-up too early")

// ErrDanceRecoveryUnavailable: el repositorio no implementa la llegada diferida ni la puesta al día.
var ErrDanceRecoveryUnavailable = errors.New("dance recovery not available")

// ReportDanceArrivalRequest es una lectura de GPS tomada por la app (a veces sin conexión) para una fiesta.
type ReportDanceArrivalRequest struct {
	EventID    string    `json:"eventId"`
	Lat        float64   `json:"lat"`
	Lng        float64   `json:"lng"`
	Accuracy   float64   `json:"accuracy"`
	ObservedAt time.Time `json:"observedAt"`
}

// DanceCatchUpRequest: TotalSteps son todos los pasos del sensor desde que cuentan (countFrom) hasta To (o el fin de
// la fiesta si To no viene o es posterior). El backend guarda el mayor entre lo que ya tenía y ese total, con topes.
//
// HealthSteps (HealthKit / Health Connect), SensorSteps (podómetro del teléfono), From y Platform son solo para saber
// después qué leyó cada teléfono (dance_step_reports): no cambian lo que se guarda y las apps viejas no los mandan. Un
// valor imposible se descarta, no hace fallar el pedido.
type DanceCatchUpRequest struct {
	EventID     string     `json:"eventId"`
	TotalSteps  int        `json:"totalSteps"`
	To          *time.Time `json:"to,omitempty"`
	From        *time.Time `json:"from,omitempty"`
	HealthSteps *int       `json:"healthSteps,omitempty"`
	SensorSteps *int       `json:"sensorSteps,omitempty"`
	Platform    string     `json:"platform,omitempty"`
}

// DanceCatchUp es una fiesta terminada (hace menos de DanceCatchUpMaxAge) en la que estuviste: la app lee el sensor
// entre CountFrom y EndsAt y manda el total. Con llegada por geocerca, CountFrom es el INICIO de la fiesta (el margen de
// DanceArrivalLookback es solo para el conteo en vivo): después de la fiesta se sabe que estuviste y Salud tiene todo.
type DanceCatchUp struct {
	EventID   string    `json:"eventId"`
	Title     string    `json:"title"`
	CountFrom time.Time `json:"countFrom"`
	EndsAt    time.Time `json:"endsAt"`
	Steps     int       `json:"steps"`
}

// ErrNotCrewHost: la acción es solo para quien creó la crew.
var ErrNotCrewHost = errors.New("only the crew host can do this")

// ErrNotCrewMember: la acción es solo para miembros de la crew (sumar amigos, asociar eventos).
var ErrNotCrewMember = errors.New("only crew members can do this")

// ErrCrewHostCannotLeave: quien creó la crew no se va; la borra (DELETE /v1/crews/{id}).
var ErrCrewHostCannotLeave = errors.New("the crew host cannot leave")

type CreateCrewRequest struct {
	Name      string   `json:"name"`
	// IsPublic: las públicas aparecen en el listado de Crews y cualquiera se une sin código;
	// las privadas solo con el link de invitación.
	IsPublic  bool     `json:"is_public"`
	Type      string   `json:"type"`
	MemberIDs []string `json:"member_ids"`
	EventID   *string  `json:"event_id,omitempty"`
	EventIDs  []string `json:"event_ids,omitempty"`
}

type DanceService interface {
	SyncSteps(ctx context.Context, userID string, req SyncDanceRequest) (*domain.DanceSession, error)
	CreatePermanentCrew(ctx context.Context, creatorID string, req CreateCrewRequest) (map[string]interface{}, error)
	JoinPermanentCrew(ctx context.Context, userID, codeOrID string) (map[string]interface{}, error)
	JoinPublicCrew(ctx context.Context, userID, squadID string) (map[string]interface{}, error)
	SetCrewVisibility(ctx context.Context, squadID, userID string, isPublic bool) error
	// DeleteCrew borra una crew permanente o temporal con su chat. Solo quien la creó (ErrNotCrewHost).
	DeleteCrew(ctx context.Context, squadID, userID string) error
	AddCrewMembers(ctx context.Context, squadID string, memberIDs []string, actorUserID string) (map[string]interface{}, error)
	// RemoveCrewMember saca a userID de la crew: la propia persona (salir) o el host. ErrNotCrewMember si no es
	// integrante, ErrNotCrewHost si quien lo pide no puede y ErrCrewHostCannotLeave si es el host.
	RemoveCrewMember(ctx context.Context, squadID, userID, actorUserID string) error
	// CanViewCrew: las públicas y las temporales las ve cualquiera; las privadas y las del matcher, sus integrantes.
	CanViewCrew(ctx context.Context, squadID, viewerID string) (bool, error)
	AddCrewEvent(ctx context.Context, squadID, eventID, userID string) error
	GetCrewLeaderboards(ctx context.Context, squadID string, eventID *string) (map[string]interface{}, error)
	GetUserCrews(ctx context.Context, userID string) ([]map[string]interface{}, error)
	GetAllCrews(ctx context.Context) ([]map[string]interface{}, error)
	GetUserDanceSessions(ctx context.Context, userID string) ([]map[string]interface{}, error)
	GetCrewByID(ctx context.Context, squadID string) (map[string]interface{}, error)
	IsCrewMember(ctx context.Context, squadID, userID string) (bool, error)
	RegenerateCrewInviteCode(ctx context.Context, squadID, userID string) (string, error)
	GetCrewInvitePreview(ctx context.Context, inviteCode, viewerID string) (map[string]interface{}, error)
	GetCrewEvents(ctx context.Context, squadID string) ([]map[string]interface{}, error)
	// GetEventLiveRanking es el ranking de la fiesta tal como lo puede ver viewerID ("" = sin sesión): los totales cuentan
	// a todos, pero un perfil privado solo aparece para quien lo sigue, y nadie aparece con un bloqueo de por medio.
	GetEventLiveRanking(ctx context.Context, eventID, viewerID string) (map[string]interface{}, error)
	// ReportArrival registra tu llegada con una lectura tomada antes (ErrDanceArrivalRejected si no te pone ahí).
	ReportArrival(ctx context.Context, userID string, req ReportDanceArrivalRequest) (*domain.DanceArrival, error)
	// PendingCatchUps lista las fiestas terminadas hace poco en las que estuviste.
	PendingCatchUps(ctx context.Context, userID string) ([]DanceCatchUp, error)
	// CatchUpSteps guarda el total de pasos de una fiesta terminada y devuelve los que quedaron.
	CatchUpSteps(ctx context.Context, userID string, req DanceCatchUpRequest) (int, error)
}

type TicketInfoResult struct {
	Source      *string             `json:"source"`
	TicketTiers []domain.TicketTier `json:"ticketTiers"`
}

type AiTicketService interface {
	FetchEventTickets(ctx context.Context, title, date, location, country, ticketURL string) (*TicketInfoResult, error)
}

type ContentModerationService interface {
	ValidateContent(ctx context.Context, content string) error
}

// CommunityWallService: el muro solo lo ven y usan los miembros de la comunidad y su equipo (RRPP).
type CommunityWallService interface {
	ListWall(ctx context.Context, communityID, viewerID string, limit, offset int) ([]domain.WallPost, int, error)
	CreateWallPost(ctx context.Context, communityID, authorID, content string) (*domain.WallPost, error)
	ToggleLike(ctx context.Context, communityID, postID, userID string) (liked bool, count int, err error)
	ToggleReaction(ctx context.Context, communityID, postID, userID, emoji string) ([]domain.WallReaction, error)
	ListComments(ctx context.Context, communityID, postID, viewerID string, limit, offset int) ([]domain.EventComment, int, error)
	CreateComment(ctx context.Context, communityID, postID, authorID, content string) (*domain.EventComment, error)
}
