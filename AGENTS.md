# Root Backend Service

This project is the backend for **root**, serving APIs for features like the Squad Matcher, KYC verification, and user management.
The application is built with **Go (Golang)**.

## Project Architecture
- **Clean Architecture:** The codebase follows a clean architecture pattern, organized mainly within the `internal/` directory.
  - `internal/core/domain/`: Contains domain models (e.g., `KycSession`).
  - `internal/core/ports/`: Defines interfaces for repositories and services.
  - `internal/core/services/`: Contains core business logic and use cases.
  - `internal/adapters/`: Contains implementations of ports (e.g., database repositories, external API clients like AWS S3 or Gemini).
- **Entrypoint:** The main application entrypoint is located under the `cmd/api/` directory.

## Project Logic & Domain Context
- **KYC (Know Your Customer):** The service handles identity verification sessions (`KycSession`) which are crucial for the "verified only" feature of the Squad Matcher. Uses Google Gemini Flash 2.5 for biometric and document data extraction.
- **Event & Squad Management:** The backend manages the lifecycle of events, user swipes, and the algorithm that matches users into Squads.

## AI Agent Instructions
- **Go Best Practices:** Write idiomatic Go code. Use standard libraries where possible.
- **Clean Architecture Rules:** Never import `adapters` into `core`. Core domain and logic must remain framework-agnostic. Dependency injection must happen at the entrypoint (`main.go`).
- **Database Rules (PostgreSQL):**
  - **Schema changes go in versioned migrations** (goose): add `internal/adapters/repository/postgres/migrations/sql/NNNNN_description.sql`. Never add statements to a repository `InitSchema`: those are frozen as migration 1 (the baseline) and no longer run on startup. See that folder's `README.md`.
  - Be careful with `JSONB` columns. Do not insert empty strings `""` into JSONB columns as it causes silent transaction rollbacks. Use `NULLIF($n, '')::jsonb` in SQL queries or handle nulls properly in Go.
- **Error Handling:** 
  - Use clear and context-rich error wrapping (`fmt.Errorf("...: %w", err)`).
  - ALWAYS check the returned `error` from repository methods (e.g., `UpdateSession`) inside HTTP handlers, and return appropriate HTTP 500 status codes instead of failing silently.
- **Generative AI SDKs:** When using `genai.ImageData` for the Google Gemini Go SDK, pass the bare format name (e.g., `"jpeg"`, `"png"`), not the full MIME type (`"image/jpeg"`).
- **Testing:** Include tests for any new services or adapters in their respective packages.

## Recent Changes & Known Behaviors
- **User Onboarding & Auth:**
  - Added support for updating missing profile data (Google Auth) via `PUT /v1/users/me`.
  - Added a public endpoint `GET /v1/users/check-username` for real-time alias availability checks.
  - Usernames are strictly stored and validated in lowercase.
  - Added `Country` (VARCHAR(2)) to the `users` table schema to store user country.
- **KYC Enhancements:**
  - Gemini prompt for KYC explicitly validates that the document's country matches the `expectedCountry` registered by the user. Mismatches force the match score below 50.
- **Search System:**
  - `SearchUsers` strictly omits the currently authenticated user (`id != $2`) to prevent self-discovery.
  - Important: Context user ID is stored under `UserIDKey` (custom type), not the string `"userID"`. Unauthenticated searches use a dummy UUID fallback (`00000000-0000-0000-0000-000000000000`) to prevent PostgreSQL type errors.

- **Afters + "Mandanos tu evento":** user-hosted after-parties (`afters`, `after_attendees`, `after_reports`) and event submissions reviewed by an ADMIN (`event_submissions`). Creating/editing requires KYC (`RequireKyc` middleware + service check); viewing/joining requires session and 18+ by `users.dob` (empty dob = underage). The address only leaves the API in `AfterDetail` for allowed viewers. Contract, rules and decisions: `AFTERS.md`. Opt-in PostgreSQL integration test: `AFTERS_TEST_USE_LOCAL_ENV=1`.
- **Event slugs (`/events/danzeria-presenta-greggio`):** `events.slug` (unique, NOT NULL) is set by the `events_set_slug` BEFORE INSERT trigger, so every insert path gets one (admin, CSV, weekly import, approved submissions, `cmd/` scripts). Lowercase, no accents, `-` separated, max 60; on collision or a reserved word it adds the date (`-28-nov`) and then `-2`, `-3`… It never changes when the title is edited. `GET /v1/events/{id}` accepts the UUID or the slug (`eventLookupClause`); every other `/events/{id}/...` endpoint still takes the UUID, and code after the lookup must use `event.ID`, never the URL value. Schema, backfill and reserved words: `event_slug.go`. Opt-in integration test: `TestEventSlugPostgresIntegration` (`AFTERS_TEST_USE_LOCAL_ENV=1`).
- **Temporary Crews:** crews tied to one event (`squads.type='temporary'`), joined by host-approved requests (`crew_join_requests`). Reuses `squads`/`squad_members`/chat `CREWS`; one temporary crew per user and event is enforced by the partial unique index on `squad_members(temp_event_id, user_id)`. Contract and rules: the "Crews temporales" section of the frontend `API_Specs.md`. The PostgreSQL integration test is opt-in (`TEMP_CREW_TEST_USE_LOCAL_ENV=1`) and runs in an isolated schema.

- **Security hardening (Nov 2026):** CORS only allows known origins (`internal/adapters/handlers/cors.go`; extra ones via `CORS_ALLOWED_ORIGINS`) and no credentials. The server refuses to start without `JWT_SECRET` (no fallback secret). `POST /v1/events/bulk-csv` is ADMIN-only; `POST /v1/events/image` is ADMIN/RRPP. Every image upload (events, posts, KYC, avatar) is validated by content (`readImageUpload`: JPG/PNG/WebP, GIF only for posts) and the S3 key never uses the client filename. Dance steps are capped in SQL (`ports.MaxDanceStepsPerMinute`, `ports.MaxDanceStepsPerSession`) and client start/end times are ignored. The old mock crew endpoints (`/crews/deck`, `/crews/swipe`) and the unsigned KYC webhook were removed; the MercadoPago webhook only accepts numeric ids and checks `x-signature` when `MERCADOPAGO_WEBHOOK_SECRET` is set.
- **Community wall (Muro):** `GET/POST /v1/communities/{id}/wall`, `POST .../wall/{postID}/like`, `POST .../wall/{postID}/reactions` (`{"emoji"}`, one keyboard emoji, `domain.IsSingleEmoji`), `GET/POST .../wall/{postID}/comments` (oldest first). Session + membership required (members or `CanPublish` staff). Text only; posts (≤2000) and comments (≤1000) go through the same `ContentModerationService` as post comments (422 on violation). Stored in `posts` with `is_wall_post=TRUE` for member posts (staff text posts are regular announcements and notify); likes in `post_likes`, reactions in `post_reactions` (PK post/user/emoji), comments in `comments` (`target_type='post'`). Schema lives in `communityWallSchema()` (run by `communityRepository.InitSchema`). Member posts are excluded from `/announcements`, unread counts and the following feed; reports/hiding/blocks reuse the existing post/comment paths. Opt-in integration test: `COMMUNITY_WALL_TEST_USE_LOCAL_ENV=1 go test ./internal/adapters/repository/postgres -run TestCommunityWallPostgresIntegration`.
- **Crear comunidades (`POST /v1/communities`):** solo RRPP o ADMIN (si no, 403). Quien la crea queda como `pr_owner_id` y primer miembro, y es el único (con sus managers o un ADMIN) que la gestiona: el rol RRPP global no da permisos sobre comunidades ajenas (`Community.CanPublish`). El slug sale del nombre (`domain.CommunitySlug`); si está tomado se prueba `-2`, `-3`… Nombre, zona y descripción pasan por la moderación (422). Las comunidades sembradas en `InitSchema` son solo Electrónica (Cachengue y Reggaetón se sacaron).
- **Picos de tráfico (Dic 2026):** `SESSION_CACHE_TTL` por defecto pasó a 60 s (el cambio de contraseña y la baja de cuenta limpian el caché en el acto en la instancia que los procesa). Cada pedido lleva un deadline de `HTTP_REQUEST_TIMEOUT` (15 s; `0` lo apaga) salvo WebSocket, subidas multipart, `/v1/kyc/sessions/{id}/submit` y `/v1/ai/enhance-text` (`request_timeout.go`); si vence (por ejemplo esperando una conexión del pool) se responde 503 `{"status":"error","message"}` con `Retry-After`, y si no se pudo validar la sesión a tiempo también es 503 (`domain.ErrSessionUnavailable`), nunca 401. El catálogo (`GET /v1/events` y `/featured`) cachea en memoria la parte pública por `EVENTS_CACHE_TTL` (20 s; `0` la apaga, tope `EVENTS_CACHE_MAX_ENTRIES`=256) con singleflight; `userRsvp` se lee aparte por request (`GetUserRSVPs`). Un solo cliente Gemini (`ai.GeminiClient`) para moderación, KYC y entradas. En KYC, un error pasajero de Gemini/S3 (`kyc.IsTransientError`) deja la sesión en su estado anterior y responde 503. `main.go` loguea `db.Stats()` cada 60 s.
- **Avisos de solicitudes de seguimiento (perfil privado):** pedir seguir un perfil privado notifica al dueño (`social.follow_request`, categoría `social`, centro + push, `data.username` de quien pide; el front abre `/settings/follow-requests`) y aceptar notifica a quien pidió (`social.follow_accepted`, `data.username` de quien aceptó; abre su perfil). Dedupe permanente por persona (`follow_request:{requester}`, `follow_accepted:{owner}`, hasta el prune de 90 días): cancelar y volver a pedir no repite el push. Rechazar no avisa. Volver el perfil público convierte las pendientes en seguidores sin avisar (nadie "aceptó", sería una tanda de pushes y avisaría a quienes se estaba ignorando). Con un bloqueo en cualquier sentido no se notifica (`blockedPair`). `GET /v1/notifications` trae `pendingFollowRequests` (mismo criterio que `ListFollowRequests`); `GET /v1/users/me` sigue siendo un mock y no se usa para esto.
