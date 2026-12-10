// Package appconfig serves GET /app/config: the minimum supported app versions
// and the feature flags the mobile apps read at start-up. Values come from the
// environment (see internal/config); no database is involved.
package appconfig

import (
	"net/http"

	"github.com/labstack/echo/v4"

	"mentorix-backend/internal/config"
)

const cacheControl = "public, max-age=300"

// MinSupportedVersion holds the oldest app build, MAJOR.MINOR.PATCH, per platform.
type MinSupportedVersion struct {
	IOS     string `json:"ios"`
	Android string `json:"android"`
}

// Flags are the feature switches the apps honour.
type Flags struct {
	ArenaEnabled    bool `json:"arena_enabled"`
	HealthEnabled   bool `json:"health_enabled"`
	TimersEnabled   bool `json:"timers_enabled"`
	StickersEnabled bool `json:"stickers_enabled"`
}

// Response is the GET /app/config body.
type Response struct {
	MinSupportedVersion MinSupportedVersion `json:"min_supported_version"`
	Flags               Flags               `json:"flags"`
}

// Register mounts GET /app/config. It needs no authentication and tells caches
// to keep the answer for five minutes. An empty minimum version, as in a zero
// Config, is served as the default "0.0.0".
func Register(e *echo.Echo, cfg config.Config) {
	body := Response{
		MinSupportedVersion: MinSupportedVersion{
			IOS:     versionOrDefault(cfg.MinSupportedVersionIOS),
			Android: versionOrDefault(cfg.MinSupportedVersionAndroid),
		},
		Flags: Flags{
			ArenaEnabled:    cfg.FlagArenaEnabled,
			HealthEnabled:   cfg.FlagHealthEnabled,
			TimersEnabled:   cfg.FlagTimersEnabled,
			StickersEnabled: cfg.FlagStickersEnabled,
		},
	}
	e.GET("/app/config", func(c echo.Context) error {
		c.Response().Header().Set(echo.HeaderCacheControl, cacheControl)
		return c.JSON(http.StatusOK, body)
	})
}

func versionOrDefault(v string) string {
	if v == "" {
		return config.DefaultMinSupportedVersion
	}
	return v
}
