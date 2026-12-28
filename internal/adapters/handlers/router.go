package handlers

import (
	"net/http"
	"root-backend-service/internal/core/ports"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
)

type RouterConfig struct {
	AuthHandler         *AuthHandler
	UserHandler         *UserHandler
	PostHandler         *PostHandler
	EventHandler        *EventHandler
	CommunityHandler    *CommunityHandler
	KycHandler          *KycHandler
	SearchHandler       *SearchHandler
	ChatHandler         *ChatHandler
	TransferHandler     *TransferHandler
	SurveyHandler       *SurveyHandler
	BadgeHandler        *BadgeHandler
	BadgeMedia          *BadgeMediaHandler
	ReviewReminder      *ReviewReminderHandler
	AIHandler           *AIHandler
	MatchHandler        *MatchHandler
	DanceHandler        *DanceHandler
	AppHandler          *AppHandler
	TempCrewHandler     *TempCrewHandler
	ChatRealtime        *ChatRealtime
	PushHandler         *PushHandler
	NotificationHandler *NotificationHandler
	PasswordRecovery    *PasswordRecoveryHandler
	Moderation          *ModerationHandler
	ValidateSession     ports.SessionValidator
	// Afters y "Mandanos tu evento". ViewerAccess alimenta RequireKyc/RequireAdmin; sin él esos endpoints responden 503.
	AfterHandler           *AfterHandler
	EventSubmissionHandler *EventSubmissionHandler
	ViewerAccess           ports.ViewerAccessRepository
	// Muro de comunidades. Opcional: sin él no se montan sus rutas.
	CommunityWallHandler *CommunityWallHandler
	// Eventos de prueba ocultos (GET/POST/DELETE /v1/test-events). Opcional: sin él no se montan sus rutas.
	TestEventHandler *TestEventHandler
	// "Buscar a la crew" (/v1/crews/{id}/finder). Opcional: sin él no se montan sus rutas.
	CrewFinderHandler *CrewFinderHandler
	// Links de RRPP (?rp=): atribución, panel y ranking por evento. Opcional: sin él no se montan sus rutas.
	RRPPReferralHandler *RRPPReferralHandler
	// Link de entradas de cada RRPP oficial (/v1/rrpp/me/ticket-links, /v1/events/{id}/rrpps/{userId}/ticket-url).
	// Opcional: sin él no se montan sus rutas.
	RRPPTicketLinkHandler *RRPPTicketLinkHandler
	// Clics al link de entradas (/v1/events/{id}/ticket-clicks). Opcional: sin él no se monta su ruta.
	TicketClickHandler *TicketClickHandler
	// EventVisibility oculta los eventos de prueba a quien no es tester en las rutas /events/{id}/... (404). Sin él
	// esas rutas no filtran: main.go siempre lo configura.
	EventVisibility ports.EventVisibilityChecker
	// RequestTimeout es el deadline por pedido (HTTP_REQUEST_TIMEOUT). 0 lo desactiva. No aplica a WebSocket,
	// subidas multipart ni a los endpoints con Gemini (ver skipsRequestDeadline).
	RequestTimeout time.Duration

	// Cuenta de Mercado Pago del vendedor (transferencias con Split). Nil o sin service: 503.
	PaymentAccountHandler *PaymentAccountHandler
}

func NewRouter(cfg RouterConfig) http.Handler {
	r := chi.NewRouter()

	// Middlewares
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(compressResponses())
	// Después de comprimir: el 503 por deadline se escribe a través del compresor, con su Content-Encoding.
	r.Use(requestDeadline(cfg.RequestTimeout))
	r.Use(limitBody)
	if cfg.ValidateSession != nil {
		r.Use(sessionValidationContext(cfg.ValidateSession))
	}

	// Configuración de CORS
	r.Use(cors.Handler(cors.Options{
		// Solo orígenes conocidos (web, Vercel, Capacitor). Ver cors.go y CORS_ALLOWED_ORIGINS.
		AllowOriginFunc: func(r *http.Request, origin string) bool {
			return corsOriginAllowed(origin)
		},
		AllowedMethods: []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowedHeaders: []string{"Accept", "Authorization", "Content-Type", "X-CSRF-Token"},
		ExposedHeaders: []string{"Link"},
		// La sesión viaja en el header Authorization, no en cookies: no hace falta permitir credenciales.
		AllowCredentials: false,
		MaxAge:           300,
	}))

	// Health Check
	r.Get("/health", func(w http.ResponseWriter, r *http.Request) {
		respondWithJSON(w, http.StatusOK, map[string]string{"status": "OK"})
	})

	r.Route("/v1", func(r chi.Router) {
		// Eventos de prueba: en las acciones por id de evento, 404 para quien no es tester. Va después del middleware
		// de sesión (lee el usuario). GET /events/{id} lo filtra en la misma consulta del detalle.
		visible := requireVisibleEvent(cfg.EventVisibility, "id")
		if cfg.TestEventHandler != nil {
			r.With(AuthMiddleware).Get("/test-events", cfg.TestEventHandler.List)
			r.With(AuthMiddleware).Post("/test-events", cfg.TestEventHandler.Create)
			r.With(AuthMiddleware).Delete("/test-events/{id}", cfg.TestEventHandler.Delete)
		}
		if cfg.BadgeMedia != nil {
			r.Get("/events/{id}/badge/flyer", cfg.BadgeMedia.Image)
			r.Get("/events/{id}/badge/artists/{artistID}/image", cfg.BadgeMedia.Image)
		}
		if cfg.ReviewReminder != nil {
			r.With(AuthMiddleware, visible).Post("/events/{id}/attendance/checkout", cfg.ReviewReminder.Checkout)
			r.With(AuthMiddleware).Post("/users/me/review-reminder/open", cfg.ReviewReminder.Open)
		}
		if cfg.PushHandler != nil {
			r.With(AuthMiddleware).Get("/push/status", cfg.PushHandler.Status)
			r.With(AuthMiddleware).Put("/push/devices/{id}", cfg.PushHandler.Register)
			r.With(AuthMiddleware).Delete("/push/devices/{id}", cfg.PushHandler.Remove)
		}
		if cfg.NotificationHandler != nil {
			r.Group(func(r chi.Router) {
				r.Use(AuthMiddleware)
				r.Get("/notifications", cfg.NotificationHandler.List)
				r.Patch("/notifications/{id}/read", cfg.NotificationHandler.MarkRead)
				r.Post("/notifications/read-all", cfg.NotificationHandler.MarkAllRead)
				r.Get("/users/me/notification-preferences", cfg.NotificationHandler.GetPreferences)
				r.Put("/users/me/notification-preferences", cfg.NotificationHandler.UpdatePreferences)
			})
		}
		if cfg.ChatRealtime != nil {
			r.Get("/chats/ws", cfg.ChatRealtime.ServeHTTP)
		}
		// Baja de cuenta, bloqueos y denuncias (requisitos de la App Store para contenido de usuarios).
		if cfg.Moderation != nil {
			r.Group(func(r chi.Router) {
				r.Use(AuthMiddleware)
				r.Delete("/users/me", cfg.Moderation.DeleteMe)
				r.Get("/users/me/blocks", cfg.Moderation.ListBlocks)
				r.Post("/users/{username}/block", cfg.Moderation.Block)
				r.Delete("/users/{username}/block", cfg.Moderation.Unblock)
				r.Post("/reports", cfg.Moderation.CreateReport)
			})
		}
		// Búsqueda
		r.With(OptionalAuthMiddleware).Post("/search", cfg.SearchHandler.Search)

		// 1. Usuarios y Vibe Profile
		r.Post("/auth/login", cfg.AuthHandler.Login)
		r.Post("/auth/register", cfg.AuthHandler.Register)
		r.Post("/auth/google", cfg.AuthHandler.GoogleLogin)
		r.Post("/auth/apple", cfg.AuthHandler.AppleLogin)
		if cfg.PasswordRecovery != nil {
			r.Post("/auth/forgot-password", cfg.PasswordRecovery.Request)
			r.Post("/auth/reset-password", cfg.PasswordRecovery.Reset)
		}

		r.Get("/users/check-username", cfg.UserHandler.CheckUsername)
		r.With(OptionalAuthMiddleware).Get("/users/{username}", cfg.UserHandler.GetUser)
		// Contenido del perfil: si es privado, solo lo ven su dueño y sus seguidores.
		profileContent := r.With(OptionalAuthMiddleware, cfg.UserHandler.RequireProfileAccess)
		profileContent.Get("/users/{username}/communities", cfg.CommunityHandler.GetUserCommunities)
		profileContent.Get("/users/{username}/events", cfg.EventHandler.GetUserEvents)
		profileContent.Get("/users/{username}/followers", cfg.UserHandler.ListFollowers)
		profileContent.Get("/users/{username}/following", cfg.UserHandler.ListFollowing)
		profileContent.Get("/users/{username}/posts", cfg.PostHandler.GetUserPosts)
		if cfg.BadgeHandler != nil {
			profileContent.Get("/users/{username}/badges", cfg.BadgeHandler.List)
			r.With(AuthMiddleware, visible).Get("/events/{id}/badge", cfg.BadgeHandler.Get)
		}

		r.Group(func(r chi.Router) {
			r.Use(AuthMiddleware)
			r.Post("/users/{username}/follow", cfg.UserHandler.FollowUser)
			r.Delete("/users/{username}/follow", cfg.UserHandler.UnfollowUser)
			r.Get("/users/me", cfg.UserHandler.GetMe)
			r.Get("/users/me/interests", cfg.UserHandler.GetMyInterests)
			r.Put("/users/me/interests", cfg.UserHandler.UpdateMyInterests)
			r.Put("/users/me/privacy", cfg.UserHandler.UpdatePrivacy)
			r.Get("/users/me/follow-requests", cfg.UserHandler.ListFollowRequests)
			r.Post("/users/me/follow-requests/{username}/accept", cfg.UserHandler.AcceptFollowRequest)
			r.Delete("/users/me/follow-requests/{username}", cfg.UserHandler.RejectFollowRequest)
			r.Put("/users/me", cfg.UserHandler.UpdateMe)
			r.Post("/users/me/avatar", cfg.UserHandler.UpdateAvatar)
			r.Delete("/users/me/avatar", cfg.UserHandler.RemoveAvatar)
			r.Get("/users/me/communities", cfg.CommunityHandler.GetMyCommunities)
		})

		// 2. Feed y Publicaciones
		r.With(OptionalAuthMiddleware).Get("/posts", cfg.PostHandler.GetPosts)
		r.With(OptionalAuthMiddleware).Get("/posts/{id}", cfg.PostHandler.GetPostByID)
		r.With(AuthMiddleware).Post("/posts", cfg.PostHandler.CreatePost)
		r.With(AuthMiddleware).Post("/posts/image", cfg.PostHandler.UploadImage)
		r.With(AuthMiddleware).Post("/posts/{id}/like", cfg.PostHandler.LikePost)
		r.With(AuthMiddleware).Delete("/posts/{id}", cfg.PostHandler.DeletePost)
		r.Route("/posts/{id}/comments", func(r chi.Router) {
			// Sesión opcional: con sesión se ocultan los comentarios de personas bloqueadas.
			r.With(OptionalAuthMiddleware).Get("/", cfg.PostHandler.GetPostComments)
			r.With(AuthMiddleware).Post("/", cfg.PostHandler.CommentPost)
		})

		// 3. Eventos y Entradas
		// Subida de imagen para eventos (banner)
		r.With(AuthMiddleware).Post("/events/image", cfg.EventHandler.UploadEventImage)
		// Reemplazo del flyer de un evento existente (solo ADMIN)
		r.With(AuthMiddleware).Patch("/events/{id}/image", cfg.EventHandler.UpdateEventImage)
		// Importación masiva de eventos (solo ADMIN; el importador semanal corre aparte en cmd/import_events)
		r.With(AuthMiddleware).Post("/events/bulk-csv", cfg.EventHandler.BulkCreateEventsCSV)
		r.With(OptionalAuthMiddleware).Get("/events", cfg.EventHandler.GetEvents)
		// Sesión opcional: con sesión, los destacados vienen ordenados según los intereses musicales.
		r.With(OptionalAuthMiddleware).Get("/events/featured", cfg.EventHandler.GetFeaturedEvents)
		// Opciones del filtro de ubicación de un país (zonas con eventos próximos).
		r.Get("/events/filters", cfg.EventHandler.GetEventFilters)
		r.With(AuthMiddleware).Get("/events/live-status", cfg.EventHandler.GetLiveEventStatus)
		if cfg.AppHandler != nil {
			// Lo pide la app nativa al abrirse (live-status + próximas fiestas + puestas al día).
			r.With(AuthMiddleware).Get("/app/bootstrap", cfg.AppHandler.Bootstrap)
		}
		r.With(OptionalAuthMiddleware).Get("/events/{id}", cfg.EventHandler.GetEventByID)
		r.With(AuthMiddleware, visible).Post("/events/{id}/rsvp", cfg.EventHandler.RSVPEvent)
		r.With(AuthMiddleware, visible).Delete("/events/{id}/rsvp", cfg.EventHandler.ClearRSVP)
		r.With(AuthMiddleware, visible).Get("/events/{id}/attendees/followed", cfg.EventHandler.GetFollowedGoingAttendees)
		// Crews temporales: atadas a un evento, se entra con solicitud que aprueba quien la creó.
		// Crear una o mandar una solicitud pide identidad verificada (RequireKyc).
		if cfg.TempCrewHandler != nil {
			r.With(OptionalAuthMiddleware, visible).Get("/events/{id}/temp-crews", cfg.TempCrewHandler.ListForEvent)
			r.With(AuthMiddleware, visible, RequireKyc(cfg.ViewerAccess)).Post("/events/{id}/temp-crews", cfg.TempCrewHandler.Create)
			r.With(AuthMiddleware).Get("/users/me/temp-crews", cfg.TempCrewHandler.Mine)
			r.With(AuthMiddleware).Get("/temp-crews/discover", cfg.TempCrewHandler.Discover)
		}
		// Afters: [KYC] = solo identidad verificada (RequireKyc). Ver un after es público (con sesión, +18); unirse pide KYC y +18.
		if cfg.AfterHandler != nil {
			kyc := RequireKyc(cfg.ViewerAccess)
			r.With(OptionalAuthMiddleware, visible).Get("/events/{id}/afters", cfg.AfterHandler.ListForEvent)
			r.With(OptionalAuthMiddleware).Get("/afters", cfg.AfterHandler.List)
			r.With(AuthMiddleware, kyc).Post("/afters/cover", cfg.AfterHandler.UploadCover)
			r.With(AuthMiddleware, kyc).Post("/afters", cfg.AfterHandler.Create)
			r.With(OptionalAuthMiddleware).Get("/afters/{id}", cfg.AfterHandler.Detail)
			r.With(AuthMiddleware, kyc).Patch("/afters/{id}", cfg.AfterHandler.Update)
			r.With(AuthMiddleware).Delete("/afters/{id}", cfg.AfterHandler.Remove)
			r.With(AuthMiddleware, kyc).Post("/afters/{id}/join", cfg.AfterHandler.Join)
			r.With(AuthMiddleware).Delete("/afters/{id}/join", cfg.AfterHandler.Leave)
			r.With(AuthMiddleware).Get("/afters/{id}/requests", cfg.AfterHandler.ListRequests)
			r.With(AuthMiddleware).Post("/afters/{id}/requests/{userId}/accept", cfg.AfterHandler.Accept)
			r.With(AuthMiddleware).Post("/afters/{id}/requests/{userId}/reject", cfg.AfterHandler.Reject)
			r.With(AuthMiddleware).Post("/afters/{id}/report", cfg.AfterHandler.Report)
			admin := r.With(AuthMiddleware, RequireAdmin(cfg.ViewerAccess))
			admin.Get("/admin/afters", cfg.AfterHandler.AdminList)
			admin.Post("/admin/afters/{id}/restore", cfg.AfterHandler.AdminRestore)
			admin.Post("/admin/afters/{id}/remove", cfg.AfterHandler.AdminRemove)
		}
		// Mandanos tu evento.
		if cfg.EventSubmissionHandler != nil {
			kyc := RequireKyc(cfg.ViewerAccess)
			r.With(OptionalAuthMiddleware).Get("/events/similar", cfg.EventSubmissionHandler.Similar)
			r.With(AuthMiddleware, kyc).Post("/event-submissions/flyer", cfg.EventSubmissionHandler.UploadFlyer)
			r.With(AuthMiddleware, kyc).Post("/event-submissions", cfg.EventSubmissionHandler.Create)
			r.With(AuthMiddleware).Get("/users/me/event-submissions", cfg.EventSubmissionHandler.Mine)
			admin := r.With(AuthMiddleware, RequireAdmin(cfg.ViewerAccess))
			admin.Get("/admin/event-submissions", cfg.EventSubmissionHandler.AdminList)
			admin.Post("/admin/event-submissions/{id}/publish", cfg.EventSubmissionHandler.Publish)
			admin.Post("/admin/event-submissions/{id}/reject", cfg.EventSubmissionHandler.Reject)
		}
		r.Route("/events/{id}/comments", func(r chi.Router) {
			r.With(OptionalAuthMiddleware, visible).Get("/", cfg.EventHandler.GetEventComments)
			r.With(AuthMiddleware, visible).Post("/", cfg.EventHandler.CreateEventComment)
		})
		r.Get("/events/{id}/tickets", cfg.EventHandler.GetEventTickets)

		// 4. Comunidades
		r.With(OptionalAuthMiddleware).Get("/communities", cfg.CommunityHandler.GetCommunities)
		r.With(AuthMiddleware).Post("/communities", cfg.CommunityHandler.CreateCommunity)
		r.With(AuthMiddleware).Put("/communities/{id}/cover", cfg.CommunityHandler.UploadCover)
		r.With(AuthMiddleware).Delete("/communities/{id}/cover", cfg.CommunityHandler.RemoveCover)
		r.With(OptionalAuthMiddleware).Get("/communities/{id}", cfg.CommunityHandler.GetCommunity)
		r.With(AuthMiddleware).Post("/communities/{id}/join", cfg.CommunityHandler.JoinCommunity)
		r.With(AuthMiddleware).Delete("/communities/{id}/membership", cfg.CommunityHandler.LeaveCommunity)
		r.With(OptionalAuthMiddleware).Get("/communities/{id}/announcements", cfg.PostHandler.GetCommunityAnnouncements)
		r.With(AuthMiddleware).Post("/communities/{id}/announcements", cfg.PostHandler.CreateCommunityAnnouncement)
		r.With(AuthMiddleware).Put("/communities/{id}/membership/preferences", cfg.CommunityHandler.SetMuted)
		r.With(AuthMiddleware).Post("/communities/{id}/read", cfg.CommunityHandler.MarkRead)
		r.With(AuthMiddleware).Put("/communities/{id}/announcements/{postID}/pin", cfg.CommunityHandler.SetPinned)
		r.With(AuthMiddleware).Post("/communities/{id}/reports", cfg.CommunityHandler.CreateReport)
		r.With(AuthMiddleware).Get("/communities/{id}/reports", cfg.CommunityHandler.GetReports)
		r.With(AuthMiddleware).Patch("/communities/{id}/reports/{reportID}", cfg.CommunityHandler.ReviewReport)

		// Muro: publicaciones de texto de los miembros, me gusta, reacciones con emoji y comentarios (moderados).
		if cfg.CommunityWallHandler != nil {
			r.With(AuthMiddleware).Get("/communities/{id}/wall", cfg.CommunityWallHandler.ListWall)
			r.With(AuthMiddleware).Post("/communities/{id}/wall", cfg.CommunityWallHandler.CreateWallPost)
			r.With(AuthMiddleware).Post("/communities/{id}/wall/{postID}/like", cfg.CommunityWallHandler.ToggleLike)
			r.With(AuthMiddleware).Post("/communities/{id}/wall/{postID}/reactions", cfg.CommunityWallHandler.ToggleReaction)
			r.With(AuthMiddleware).Get("/communities/{id}/wall/{postID}/comments", cfg.CommunityWallHandler.ListComments)
			r.With(AuthMiddleware).Post("/communities/{id}/wall/{postID}/comments", cfg.CommunityWallHandler.CreateComment)
		}

		// Canal de Difusión & Configuración
		r.With(OptionalAuthMiddleware).Get("/communities/{id}/chat-settings", cfg.CommunityHandler.GetChatSettings)
		r.With(AuthMiddleware).Put("/communities/{id}/chat-settings", cfg.CommunityHandler.UpdateChatSettings)
		r.With(OptionalAuthMiddleware).Get("/communities/{id}/messages", cfg.CommunityHandler.GetMessages)
		r.With(AuthMiddleware).Post("/communities/{id}/messages", cfg.CommunityHandler.SendMessage)
		r.With(AuthMiddleware).Post("/communities/{id}/messages/{messageId}/reactions", cfg.CommunityHandler.ToggleReaction)

		// Directorio de Miembros
		r.With(OptionalAuthMiddleware).Get("/communities/{id}/members", cfg.CommunityHandler.GetMembers)
		r.With(AuthMiddleware).Delete("/communities/{id}/members/{userId}", cfg.CommunityHandler.KickMember)

		// Eventos Promocionados (soporta /events y /promoted-events)
		r.With(OptionalAuthMiddleware).Get("/communities/{id}/events", cfg.CommunityHandler.GetPromotedEvents)
		r.With(AuthMiddleware).Put("/communities/{id}/events", cfg.CommunityHandler.UpdatePromotedEvents)
		r.With(OptionalAuthMiddleware).Get("/communities/{id}/promoted-events", cfg.CommunityHandler.GetPromotedEvents)
		r.With(AuthMiddleware).Put("/communities/{id}/promoted-events", cfg.CommunityHandler.UpdatePromotedEvents)

		// 5. Crews Matcher (Event Squads)
		r.With(AuthMiddleware).Get("/crews/matches", cfg.MatchHandler.GetMatches)
		r.With(AuthMiddleware).Post("/crews/{id}/chat", cfg.MatchHandler.EnsureSquadChat)
		r.With(AuthMiddleware, requireVisibleEvent(cfg.EventVisibility, "eventId")).Post("/events/{eventId}/swipes", cfg.MatchHandler.HandleSwipe)

		// 6. KYC (Verificación de Identidad)
		// Requieren sesión: el dueño de la sesión KYC sale del JWT, nunca del body.
		r.Group(func(r chi.Router) {
			r.Use(AuthMiddleware)
			r.Post("/kyc/sessions", cfg.KycHandler.CreateSession)
			r.Post("/kyc/sessions/{id}/document", cfg.KycHandler.UploadDocument)
			r.Post("/kyc/sessions/{id}/face", cfg.KycHandler.UploadFace)
			r.Post("/kyc/sessions/{id}/submit", cfg.KycHandler.SubmitSession)
			r.Get("/kyc/sessions/{id}/status", cfg.KycHandler.GetStatus)
		})

		// 7. Autenticados Generales (Encuestas)
		r.Group(func(r chi.Router) {
			r.Use(AuthMiddleware)
			r.Get("/users/me/pending-surveys", cfg.SurveyHandler.GetPendingSurveys)
			r.With(visible).Post("/events/{id}/surveys", cfg.SurveyHandler.SubmitSurvey)
		})

		// 11. AI Assistant
		r.With(AuthMiddleware).Post("/ai/enhance-text", cfg.AIHandler.EnhanceText)

		// Transfers y Chats
		r.Group(func(r chi.Router) {
			r.Use(AuthMiddleware)

			// Transfers (reventa de entradas): por ahora solo ADMIN; TRANSFERS_ENABLED cambia quién las ve. Ver transfers_flag.go.
			r.Group(func(r chi.Router) {
				r.Use(requireTransfersAccess(cfg.ViewerAccess))
				r.Get("/transfers", cfg.TransferHandler.GetTransfers)
				// Publicar pide la identidad verificada; las demás reglas (cuenta de Mercado Pago, tanda, precio) las
				// valida el servicio.
				r.With(RequireKyc(cfg.ViewerAccess)).Post("/transfers", cfg.TransferHandler.CreateTransfer)
				r.With(RequireKyc(cfg.ViewerAccess)).Post("/transfers/proofs", cfg.TransferHandler.UploadProof)
				r.Get("/transfers/{id}", cfg.TransferHandler.GetTransfer)
				// Reservar pide KYC (la reserva abre el chat con el vendedor); start-deal es el nombre viejo.
				r.With(RequireKyc(cfg.ViewerAccess)).Post("/transfers/{id}/reserve", cfg.TransferHandler.ReserveTransfer)
				r.With(RequireKyc(cfg.ViewerAccess)).Post("/transfers/{id}/start-deal", cfg.TransferHandler.ReserveTransfer)
				r.With(RequireKyc(cfg.ViewerAccess)).Post("/transfers/{id}/pay", cfg.TransferHandler.PayTransfer)
				r.Patch("/transfers/{id}/status", cfg.TransferHandler.UpdateStatus)
				r.Post("/transfers/{id}/deliver", cfg.TransferHandler.DeliverTicket)
				r.Post("/transfers/{id}/confirm", cfg.TransferHandler.ConfirmReceived)
				// Disputas (B10): el comprador reclama, el vendedor responde y un ADMIN decide.
				r.Post("/transfers/{id}/dispute", cfg.TransferHandler.OpenDispute)
				r.Get("/transfers/{id}/dispute", cfg.TransferHandler.GetDispute)
				r.Post("/transfers/{id}/dispute/reply", cfg.TransferHandler.ReplyDispute)
				r.With(RequireAdmin(cfg.ViewerAccess)).Get("/admin/transfers/disputes", cfg.TransferHandler.AdminListDisputes)
				r.With(RequireAdmin(cfg.ViewerAccess)).Post("/admin/transfers/{id}/resolve", cfg.TransferHandler.AdminResolveDispute)
				// Conectar la cuenta de Mercado Pago para vender (el callback va afuera, sin sesión).
				r.With(RequireKyc(cfg.ViewerAccess)).Get("/payments/mercadopago/connect", cfg.PaymentAccountHandler.Connect)
				r.Get("/payments/mercadopago/account", cfg.PaymentAccountHandler.Account)
				r.Delete("/payments/mercadopago/account", cfg.PaymentAccountHandler.Disconnect)
			})

			// Chats
			r.Get("/chats", cfg.ChatHandler.GetUserChats)
			r.Post("/chats/direct", cfg.ChatHandler.CreateDirectChat)
			r.Get("/chats/{id}", cfg.ChatHandler.GetChatByID)
			r.Get("/chats/{id}/messages", cfg.ChatHandler.GetMessages)
			r.Post("/chats/{id}/messages", cfg.ChatHandler.SendMessage)
			r.Patch("/chats/{id}/messages/read", cfg.ChatHandler.MarkMessagesRead)
			r.Post("/chats/{id}/receipts", cfg.ChatHandler.AcknowledgeMessages)
		})

		// Dance Ranker
		r.Route("/dance", func(r chi.Router) {
			r.With(AuthMiddleware).Post("/sync", cfg.DanceHandler.SyncSteps)
			r.With(AuthMiddleware).Post("/arrival", cfg.DanceHandler.ReportArrival)
			r.With(AuthMiddleware).Get("/catch-up", cfg.DanceHandler.PendingCatchUps)
			r.With(AuthMiddleware).Post("/catch-up", cfg.DanceHandler.CatchUpSteps)
			r.With(AuthMiddleware).Get("/sessions", cfg.DanceHandler.GetMyDanceSessions)
			r.With(OptionalAuthMiddleware, visible).Get("/events/{id}/ranking", cfg.DanceHandler.GetEventLiveRanking)
		})
		r.With(OptionalAuthMiddleware, visible).Get("/events/{id}/live-ranking", cfg.DanceHandler.GetEventLiveRanking)
		if cfg.CrewFinderHandler != nil {
			r.With(AuthMiddleware).Post("/finder/auto-share", cfg.CrewFinderHandler.AutoShare)
			r.With(AuthMiddleware).Get("/finder/auto-share", cfg.CrewFinderHandler.GlobalAutoShare)
			r.With(AuthMiddleware).Put("/finder/auto-share", cfg.CrewFinderHandler.SetGlobalAutoShare)
			r.With(AuthMiddleware).Post("/finder/background", cfg.CrewFinderHandler.Background)
		}
		if cfg.RRPPReferralHandler != nil {
			r.With(AuthMiddleware).Post("/rrpp/referrals", cfg.RRPPReferralHandler.Claim)
			r.With(AuthMiddleware).Get("/rrpp/me", cfg.RRPPReferralHandler.Panel)
			r.With(AuthMiddleware, visible).Get("/events/{id}/rrpp-ranking", cfg.RRPPReferralHandler.EventRanking)
		}
		if cfg.TicketClickHandler != nil {
			// Sin sesión: lo llama la ruta /r/<evento> de la web al salir a la ticketera.
			r.Post("/events/{id}/ticket-clicks", cfg.TicketClickHandler.Click)
		}
		if cfg.RRPPTicketLinkHandler != nil {
			r.With(AuthMiddleware).Get("/rrpp/me/ticket-links", cfg.RRPPTicketLinkHandler.MyTicketLinks)
			r.With(AuthMiddleware).Get("/rrpp/ticket-links", cfg.RRPPTicketLinkHandler.AllTicketLinks)
			r.With(AuthMiddleware, visible).Put("/events/{id}/rrpps/{userId}/ticket-url", cfg.RRPPTicketLinkHandler.SetTicketURL)
			r.With(AuthMiddleware, visible).Delete("/events/{id}/rrpps/{userId}/ticket-url", cfg.RRPPTicketLinkHandler.ClearTicketURL)
		}
		r.Route("/crews", func(r chi.Router) {
			r.With(OptionalAuthMiddleware).Get("/", cfg.DanceHandler.GetMyCrews)
			r.With(AuthMiddleware).Post("/", cfg.DanceHandler.CreatePermanentCrew)
			r.With(AuthMiddleware).Post("/join/{inviteCode}", cfg.DanceHandler.JoinPermanentCrew)
			r.With(OptionalAuthMiddleware).Get("/invite/{code}", cfg.DanceHandler.PreviewCrewInvite)
			r.With(AuthMiddleware).Post("/{id}/invite-code/regenerate", cfg.DanceHandler.RegenerateInviteCode)
			r.With(AuthMiddleware).Post("/{id}/members", cfg.DanceHandler.AddCrewMembers)
			r.With(AuthMiddleware).Delete("/{id}/members/{userId}", cfg.DanceHandler.RemoveCrewMember)
			r.With(AuthMiddleware).Post("/{id}/join", cfg.DanceHandler.JoinPublicCrew)
			r.With(AuthMiddleware).Patch("/{id}", cfg.DanceHandler.UpdateCrewVisibility)
			r.With(AuthMiddleware).Delete("/{id}", cfg.DanceHandler.DeleteCrew)
			r.With(OptionalAuthMiddleware, cfg.DanceHandler.RequireVisibleCrew).Get("/{id}", cfg.DanceHandler.GetCrewByID)
			r.With(OptionalAuthMiddleware, cfg.DanceHandler.RequireVisibleCrew).Get("/{id}/rankings", cfg.DanceHandler.GetCrewLeaderboards)
			r.With(OptionalAuthMiddleware, cfg.DanceHandler.RequireVisibleCrew).Get("/{id}/events", cfg.DanceHandler.GetCrewEvents)
			r.With(AuthMiddleware).Post("/{id}/events", cfg.DanceHandler.AddCrewEvent)
			if cfg.CrewFinderHandler != nil {
				r.With(AuthMiddleware).Get("/{id}/finder", cfg.CrewFinderHandler.State)
				r.With(AuthMiddleware).Put("/{id}/finder", cfg.CrewFinderHandler.Share)
				r.With(AuthMiddleware).Delete("/{id}/finder", cfg.CrewFinderHandler.Stop)
				r.With(AuthMiddleware).Post("/{id}/finder/ping", cfg.CrewFinderHandler.Ping)
				r.With(AuthMiddleware).Put("/{id}/finder/auto", cfg.CrewFinderHandler.SetAutoShare)
			}
			if cfg.TempCrewHandler != nil {
				r.With(AuthMiddleware, RequireKyc(cfg.ViewerAccess)).Post("/{id}/join-requests", cfg.TempCrewHandler.RequestJoin)
				r.With(AuthMiddleware).Delete("/{id}/join-requests/me", cfg.TempCrewHandler.CancelMine)
				r.With(AuthMiddleware).Get("/{id}/join-requests", cfg.TempCrewHandler.ListRequests)
				r.With(AuthMiddleware).Post("/{id}/join-requests/{requestId}/accept", cfg.TempCrewHandler.Accept)
				r.With(AuthMiddleware).Post("/{id}/join-requests/{requestId}/reject", cfg.TempCrewHandler.Reject)
			}
		})
	})

	// Webhooks: sin sesión; MercadoPago se valida con x-signature (ver transfer_handler.go).
	// El webhook de KYC se quitó: no hay proveedor externo y no validaba firma.
	r.Post("/v1/webhooks/mercadopago", cfg.TransferHandler.MercadoPagoWebhook)
	// Vuelta de OAuth de Mercado Pago: sin sesión (llega desde el navegador); quién conecta sale del state cifrado.
	r.Get("/v1/payments/mercadopago/callback", cfg.PaymentAccountHandler.Callback)

	return r
}
