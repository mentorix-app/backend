// Package app wires the HTTP API: it is the one place that builds the feature
// services and mounts their handlers, shared by cmd/api and the OpenAPI
// contract check so a handler cannot ship without being checked.
package app

import (
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/labstack/echo/v4"
	"github.com/redis/go-redis/v9"

	"mentorix-backend/internal/admin"
	"mentorix-backend/internal/analytics"
	"mentorix-backend/internal/apns"
	"mentorix-backend/internal/appconfig"
	"mentorix-backend/internal/auth"
	"mentorix-backend/internal/avatar"
	"mentorix-backend/internal/avatarhttp"
	"mentorix-backend/internal/clientcompletion"
	"mentorix-backend/internal/clienthealth"
	"mentorix-backend/internal/clientsticker"
	"mentorix-backend/internal/config"
	"mentorix-backend/internal/exercise"
	"mentorix-backend/internal/health"
	httpx "mentorix-backend/internal/http"
	"mentorix-backend/internal/leaderboard"
	"mentorix-backend/internal/notification"
	"mentorix-backend/internal/program"
	"mentorix-backend/internal/subscription"
	"mentorix-backend/internal/telegram"
	"mentorix-backend/internal/telegramnotify"
	"mentorix-backend/internal/trainerclient"
	"mentorix-backend/internal/workoutcomment"
)

// Deps are the collaborators Mount needs. Pool and Redis may be nil.
type Deps struct {
	Config config.Config
	Pool   *pgxpool.Pool
	Redis  *redis.Client
	Logger *slog.Logger
	// RouteDiscovery mounts the database-backed routes even when Pool is nil.
	// The contract check sets it; the server leaves it off so a missing
	// DATABASE_URL disables those routes.
	RouteDiscovery bool
}

// Result carries what the caller needs after mounting.
type Result struct {
	// Worker is non-nil whenever a database is configured. It sends nothing without a
	// bot token or APNs settings. Mount does not start it: the server does, and closes it on shutdown.
	Worker *notification.Worker
	// TrainerClient is non-nil whenever the database-backed routes are mounted.
	TrainerClient *trainerclient.Service
	// LinkCodes is non-nil whenever the database-backed routes are mounted; the
	// bot issues Telegram link codes into it and POST /auth/telegram/link redeems them.
	LinkCodes *auth.LinkCodeStore
}

// Mount installs the API error handler and registers every HTTP route that is
// part of the OpenAPI contract. The handler goes in first so every caller, even
// one without a database, answers errors with the same body. The Telegram
// webhook is deliberately not here: it is outside OpenAPI and stays mounted by
// cmd/api.
func Mount(e *echo.Echo, d Deps) Result {
	e.HTTPErrorHandler = httpx.ErrorHandler
	cfg := d.Config
	health.RegisterLiveness(e, cfg.GitCommit)
	health.RegisterReady(e, d.Pool, d.Redis)
	appconfig.Register(e, cfg)

	if d.Pool == nil && !d.RouteDiscovery {
		if d.Logger != nil {
			d.Logger.Warn("DATABASE_URL not set; auth, exercise, and program routes are disabled")
		}
		return Result{}
	}
	pool := d.Pool

	var res Result
	limiter := auth.NewRateLimiter(
		d.Redis,
		cfg.AuthLoginRateMax,
		cfg.AuthLoginRateWindow,
	).WithLogger(d.Logger)
	subsSvc := subscription.NewService(pool)
	subscription.NewHandlers(auth.JWTMiddleware(cfg.JWTSecret)).Mount(e)

	res.LinkCodes = auth.NewLinkCodeStore(d.Redis)
	// One store for the bot and for account deletion: without Redis it is in memory,
	// and two instances would not see each other's keys.
	activeTrainers := trainerclient.NewActiveTrainerStore(d.Redis)
	authOpts := []auth.ServiceOption{
		auth.WithLinkCodes(res.LinkCodes),
		auth.WithTelegramCleanup(activeTrainers.Delete),
		auth.WithLogger(d.Logger),
	}
	if len(cfg.GoogleClientIDs) > 0 {
		authOpts = append(authOpts, auth.WithGoogleVerifier(auth.NewGoogleIDTokenVerifier(cfg.GoogleClientIDs)))
	}
	if len(cfg.AppleClientIDs) > 0 {
		authOpts = append(authOpts, auth.WithAppleVerifier(auth.NewAppleIDTokenVerifier(cfg.AppleClientIDs)))
	}
	if cfg.AppleTeamID != "" && cfg.AppleKeyID != "" && cfg.ApplePrivateKey != nil {
		authOpts = append(authOpts, auth.WithAppleRevoker(auth.NewAppleRevoker(cfg.AppleTeamID, cfg.AppleKeyID, cfg.ApplePrivateKey)))
	}
	svc := auth.NewService(pool, cfg.JWTSecret, cfg.AccessTokenTTL(), cfg.RefreshTokenTTL(), authOpts...)
	auth.NewHandlers(svc, cfg.JWTSecret, cfg.RefreshCookie, cfg.RefreshTokenTTL(), limiter,
		auth.WithSubscriptions(subsSvc),
		auth.WithAppleAndroidPackage(cfg.AppleAndroidPackage),
	).Mount(e)

	// The athlete routes and the admin's report queue share it.
	boardSvc := leaderboard.NewService(pool, cfg.JWTSecret).WithLogger(d.Logger)
	adminSvc := admin.NewService(pool)
	admin.NewHandlers(adminSvc, boardSvc, pool, cfg.JWTSecret).WithLogger(d.Logger).Mount(e)

	exSvc := exercise.NewService(pool)
	exercise.NewHandlers(exSvc, pool, cfg.JWTSecret).Mount(e)

	if pool != nil {
		var sender telegramnotify.Sender
		if cfg.BotToken != "" {
			sender = telegramnotify.NewSender(cfg.BotToken)
		}
		opts := []notification.Option{notification.WithAppLinkBase(cfg.AppLinkBaseURL)}
		if cfg.APNSPrivateKey != nil {
			opts = append(opts, notification.WithPush(apns.NewClient(cfg.APNSTeamID, cfg.APNSKeyID, cfg.APNSPrivateKey)))
		}
		res.Worker = notification.NewWorker(pool, sender, d.Logger, opts...)
	}
	progSvc := program.NewService(pool)

	program.NewHandlers(progSvc, pool, cfg.JWTSecret).Mount(e)

	var photoClient trainerclient.ProfilePhotoFetcher
	if cfg.BotToken != "" {
		photoClient = telegram.NewProfilePhotoClient(cfg.BotToken)
	}
	res.TrainerClient = trainerclient.NewService(pool, progSvc, trainerclient.InviteSettings{
		TelegramBotUsername: cfg.TelegramBotUsername,
		InviteTTL:           cfg.TrainerInviteTTL(),
	}, activeTrainers,
		trainerclient.WithAvatarSupport(cfg.JWTSecret, photoClient),
	)
	trainerclient.NewHandlers(res.TrainerClient, pool, cfg.JWTSecret).Mount(e)

	analyticsSvc := analytics.NewService(pool, cfg.JWTSecret)
	analytics.NewHandlers(analyticsSvc, pool, cfg.JWTSecret).Mount(e)

	commentSvc := workoutcomment.NewService(pool)
	workoutcomment.NewHandlers(commentSvc, pool, cfg.JWTSecret).Mount(e)

	clientcompletion.NewHandlers(clientcompletion.NewService(pool), cfg.JWTSecret).Mount(e)
	leaderboard.NewHandlers(boardSvc, pool, cfg.JWTSecret).Mount(e)
	clientsticker.NewHandlers(clientsticker.NewService(pool), cfg.JWTSecret).Mount(e)
	clienthealth.NewHandlers(clienthealth.NewService(pool), auth.TrainerMiddleware(pool), cfg.JWTSecret).Mount(e)
	notification.NewHandlers(notification.NewSettingsService(pool), cfg.JWTSecret).Mount(e)
	notification.NewDeviceHandlers(notification.NewDeviceService(pool), cfg.JWTSecret).Mount(e)

	avatarSvc := avatar.NewService(pool, cfg.JWTSecret)
	avatarhttp.NewHandlers(avatarSvc, cfg.JWTSecret, cfg.BotToken, telegram.HTTPClient).Mount(e)

	return res
}
