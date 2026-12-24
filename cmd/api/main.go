package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"

	"mentorix-backend/internal/analytics"
	"mentorix-backend/internal/app"
	"mentorix-backend/internal/avatarhttp"
	"mentorix-backend/internal/config"
	"mentorix-backend/internal/health"
	apphttp "mentorix-backend/internal/http"
	"mentorix-backend/internal/leaderboard"
	"mentorix-backend/internal/telegrambot"
	"mentorix-backend/internal/trainerclient"
	"mentorix-backend/internal/workoutcompletion"
)

const (
	readTimeout  = 15 * time.Second
	writeTimeout = 15 * time.Second
	idleTimeout  = 60 * time.Second
	bodyLimit    = "1M"
	shutdownTTL  = 10 * time.Second

	// workerCloseTTL covers one delivery (notification.DeliveryBudget). With shutdownTTL
	// and notification.CloseGrace it stays under the 30 seconds Render allows.
	workerCloseTTL = 15 * time.Second

	webhookRetryPause = 30 * time.Second
)

func main() {
	config.LoadDotenv()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))

	cfg, err := config.Load()
	if err != nil {
		logger.Error("config load failed", "error", err)
		os.Exit(1)
	}

	ctx := context.Background()
	lifetimeCtx, cancelLifetime := context.WithCancel(ctx)
	defer cancelLifetime()
	pool, err := health.NewPool(ctx, cfg.DatabaseURL)
	if err != nil {
		logger.Error("database pool failed", "error", err)
		os.Exit(1)
	}
	if pool != nil {
		defer func() {
			pool.Close()
		}()
	}

	rdb, err := health.NewRedisClient(cfg.RedisURL)
	if err != nil {
		logger.Error("redis client failed", "error", err)
		os.Exit(1)
	}
	if rdb != nil {
		defer func() {
			if err := rdb.Close(); err != nil {
				logger.Error("redis close failed", "error", err)
			}
		}()
	}

	e := echo.New()
	apphttp.ConfigureIPExtractor(e, cfg.TrustedProxyCIDRs)
	e.HideBanner = true
	e.HidePort = true
	e.Use(middleware.RequestID())
	e.Use(apphttp.RequestLog(logger))
	e.Use(apphttp.BFFClientIP(cfg.BFFSharedSecret, logger))
	e.Use(middleware.Recover())
	// The photo upload has its own, larger limit on its route.
	e.Use(middleware.BodyLimitWithConfig(middleware.BodyLimitConfig{Skipper: avatarhttp.SkipGlobalBodyLimit, Limit: bodyLimit}))

	if len(cfg.CORSAllowedOrigins) > 0 {
		e.Use(middleware.CORSWithConfig(middleware.CORSConfig{
			AllowOrigins:     cfg.CORSAllowedOrigins,
			AllowMethods:     []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions},
			AllowHeaders:     []string{echo.HeaderOrigin, echo.HeaderContentType, echo.HeaderAccept, echo.HeaderAuthorization},
			AllowCredentials: true,
			MaxAge:           86400,
		}))
	}

	mounted := app.Mount(e, app.Deps{
		Config: cfg,
		Pool:   pool,
		Redis:  rdb,
		Logger: logger,
	})
	worker := mounted.Worker
	if worker != nil {
		if !worker.Sends() {
			logger.Info("neither telegram nor apns configured; notifications are queued and expire unsent")
		}
		// Claims stop when lifetimeCtx is cancelled, at the start of the shutdown.
		worker.Start(lifetimeCtx)
	}

	if pool != nil {
		// The webhook is outside OpenAPI, so it is mounted here and not by app.Mount.
		if cfg.BotToken != "" && cfg.BotWebhookURL != "" {
			workoutSvc := workoutcompletion.NewService(pool)
			workoutPending := workoutcompletion.NewPendingStore(rdb)
			botOpts := []telegrambot.BotOption{
				telegrambot.WithWorkoutCompletions(workoutSvc, workoutPending),
				telegrambot.WithAvatarCheckStore(trainerclient.NewAvatarCheckStore(rdb)),
				telegrambot.WithLinkCodes(mounted.LinkCodes),
				telegrambot.WithLeaderboards(leaderboard.NewStore(pool)),
				telegrambot.WithAppLinkBase(cfg.AppLinkBaseURL),
			}
			if cfg.ClientAnalyticsPageURL != "" {
				botOpts = append(botOpts, telegrambot.WithClientAnalyticsLink(
					analytics.NewClientLinkBuilder(cfg.ClientAnalyticsPageURL, cfg.JWTSecret),
				))
			} else {
				logger.Info("client analytics page not configured; stats button disabled")
			}
			tgBot := telegrambot.NewFromToken(cfg.BotToken, mounted.TrainerClient, botOpts...)
			e.POST("/telegram/webhook", telegrambot.WebhookHandler(cfg.BotWebhookSecret, tgBot))
			go telegrambot.RegisterWebhookWithRetry(lifetimeCtx, logger, webhookRetryPause, cfg.BotWebhookURL, func(ctx context.Context) error {
				return tgBot.RegisterWebhook(ctx, cfg.BotToken, telegrambot.WebhookConfig{
					URL:         cfg.BotWebhookURL,
					SecretToken: cfg.BotWebhookSecret,
				})
			})
		} else if cfg.BotToken != "" {
			logger.Warn("telegram bot webhook not configured; push enabled, incoming updates disabled")
		}
	}

	addr := ":" + cfg.Port
	server := &http.Server{
		Addr:         addr,
		ReadTimeout:  readTimeout,
		WriteTimeout: writeTimeout,
		IdleTimeout:  idleTimeout,
	}

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt, syscall.SIGTERM)

	logger.Info("server started", "addr", addr, "app_env", cfg.AppEnv)

	if err := serve(logger, e, server, quit, shutdownTTL, cancelLifetime, worker.Close); err != nil {
		logger.Error("shutdown failed", "error", err)
		os.Exit(1)
	}
}

// serve runs server until a signal arrives on quit. It then calls stopClaims, stops the
// server, waiting up to drainTTL for running requests, and closes the worker. The error
// is the one from stopping the server.
func serve(
	logger *slog.Logger,
	e *echo.Echo,
	server *http.Server,
	quit <-chan os.Signal,
	drainTTL time.Duration,
	stopClaims func(),
	closeWorker func(context.Context) error,
) error {
	go func() {
		if err := e.StartServer(server); err != nil && err != http.ErrServerClosed {
			logger.Error("server failed", "error", err)
			os.Exit(1)
		}
	}()

	<-quit

	logger.Info("shutting down")
	stopClaims()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), drainTTL)
	defer cancel()
	// Not e.Shutdown: it stops e.Server and e.TLSServer, not the server passed to StartServer.
	shutdownErr := server.Shutdown(shutdownCtx)

	// Queued notifications stay in the database. Wait for the one in flight to be sent
	// and marked before the deferred pool close.
	closeCtx, cancelClose := context.WithTimeout(context.Background(), workerCloseTTL)
	defer cancelClose()
	if err := closeWorker(closeCtx); err != nil {
		logger.Error("notification worker close failed", "error", err)
	}

	return shutdownErr
}
