package api

import (
	"context"
	"os"
	"time"

	"github.com/chendingplano/shared/go/api/ApiTypes"
	"github.com/chendingplano/shared/go/api/RequestHandlers"
	"github.com/chendingplano/shared/go/api/auth"
	"github.com/chendingplano/shared/go/api/emojilib"
	"github.com/chendingplano/shared/go/api/loggerutil"
	"github.com/labstack/echo/v4"
)

// RegisterCSRFMiddleware adds CSRF protection to state-changing routes.
// Call this after RegisterRoutes to protect POST/PUT/DELETE endpoints.
// Note: OAuth callbacks and login endpoints are excluded as they have
// their own CSRF protection via state parameter and origin validation.
func RegisterCSRFMiddleware(e *echo.Echo) {
	e.Use(auth.CSRFMiddleware)
}

func RegisterRoutes(e *echo.Echo) {
	var logger = loggerutil.CreateDefaultLogger("SHD_RTR_020")

	// Check if Kratos authentication is enabled
	useKratos := os.Getenv("AUTH_USE_KRATOS") == "true"

	logger.Info("Register /auth/google/login route", "use_kratos", useKratos)
	if useKratos {
		// Use Kratos OIDC for Google login - Kratos handles the full OAuth flow
		e.GET("/auth/google/login", func(c echo.Context) error {
			return auth.HandleGoogleLoginKratos(c)
		})
		// Note: With Kratos OIDC, the callback is handled by Kratos internally
		// at /self-service/methods/oidc/callback/google
		// We still register the legacy callback route for backwards compatibility
		e.GET("/auth/google/callback", func(c echo.Context) error {
			return auth.HandleGoogleCallback(c)
		})
	} else {
		e.GET("/auth/google/login", func(c echo.Context) error {
			return auth.HandleGoogleLogin(c)
		})
		e.GET("/auth/google/callback", func(c echo.Context) error {
			return auth.HandleGoogleCallback(c)
		})
	}

	logger.Info("Register /auth/github/login route")
	e.GET("/auth/github/login", func(c echo.Context) error {
		return auth.HandleGitHubLogin(c)
	})

	logger.Info("Register /auth/github/callback route")
	e.GET("/auth/github/callback", func(c echo.Context) error {
		return auth.HandleGitHubCallback(c)
	})

	// Email auth
	emailLogin := echo.HandlerFunc(auth.HandleEmailLogin)
	emailSignup := echo.HandlerFunc(auth.HandleEmailSignup)
	authMe := echo.HandlerFunc(auth.HandleAuthMe)
	if useKratos {
		emailLogin = auth.HandleEmailLoginKratos
		emailSignup = auth.HandleEmailSignupKratos
		authMe = auth.HandleAuthMeKratos
	}
	e.POST("/auth/email/login", emailLogin)
	e.POST("/auth/email/signup", emailSignup, auth.RateLimitMiddleware(auth.GetSignupRateLimiter()))
	e.GET("/auth/me", authMe)

	// Kratos-only routes
	if useKratos {
		e.POST("/auth/phone/send-code", auth.HandlePhoneSendCodeKratos)
		e.POST("/auth/phone/verify", auth.HandlePhoneVerifyCodeKratos)
		e.POST("/auth/logout", auth.HandleLogoutKratos)
		e.POST("/auth/totp/verify", auth.HandleTOTPVerifyKratos)
		e.GET("/auth/verification/flow", auth.HandleVerificationFlowKratos)
		e.POST("/auth/verification", auth.HandleVerificationSubmitKratos, auth.RateLimitMiddleware(auth.GetAuthFlowRateLimiter()))
		e.POST("/auth/recovery", auth.HandleRecoverySubmitKratos, auth.RateLimitMiddleware(auth.GetAuthFlowRateLimiter()))
		e.GET("/auth/recovery/settings", auth.HandleSettingsFlowKratos)
		e.POST("/auth/recovery/settings", auth.HandleSettingsSubmitKratos, auth.RateLimitMiddleware(auth.GetAuthFlowRateLimiter()))
	}

	// SMS courier relay (called by Kratos's "sms" courier channel, not by end
	// users - see shared/go/api/auth/sms_relay.go for the shared-secret auth).
	// Must live under "/auth" - ChenWeb's frontend-catch-all middleware
	// (server/api/routes.go) only exempts "/api", "/auth", "/shared_api",
	// "/ws" from its session-auth gate; anything else (e.g. the originally
	// used "/internal/..." path) gets treated as a protected frontend route
	// and rejected with 401 before reaching this handler at all (confirmed
	// live 2026-07-28).
	if useKratos {
		e.POST("/auth/internal/sms-courier/send", auth.HandleSMSCourierRelay)
	}

	// Shared API
	e.POST("/shared_api/v1/jimo_req", RequestHandlers.HandleJimoRequestEcho)

	// Emoji service
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	if err := emojilib.Ready(ctx, ApiTypes.SharedDBHandle); err != nil {
		logger.Warn("Emoji BM25 search unavailable at startup", "error", err)
	}
	cancel()
	e.GET("/shared_api/v1/emojis/search", RequestHandlers.HandleSearchEmojiLibrary)
	e.GET("/shared_api/v1/emojis/categories", RequestHandlers.HandleEmojiCategories)
	e.GET("/shared_api/v1/emojis/readiness", RequestHandlers.HandleEmojiReadiness)
	e.GET("/shared_api/v1/emojis/notices/:name", RequestHandlers.HandleEmojiNotice)
	e.GET("/shared_api/v1/emojis/by-id/:id", RequestHandlers.HandleGetEmoji)
	e.GET("/shared_api/v1/emojis/by-id/:id/svg", RequestHandlers.HandleEmojiSVG)
	// Icon service
	e.GET("/shared_api/v1/icons/search", RequestHandlers.HandleSearchIconLibrary)
	e.GET("/shared_api/v1/icons/by-name/:name/svg", RequestHandlers.HandleGetIconLibrarySVG)
	e.POST("/shared_api/v1/icons/library", RequestHandlers.HandleAddIconLibraryIcon)
	e.GET("/shared_api/v1/icons", RequestHandlers.HandleListIcons)
	e.GET("/shared_api/v1/icons/categories", RequestHandlers.HandleGetCategories)
	e.GET("/shared_api/v1/icons/:id", RequestHandlers.HandleGetIcon)
	e.POST("/shared_api/v1/icons", RequestHandlers.HandleUploadIcon)
	e.DELETE("/shared_api/v1/icons/:id", RequestHandlers.HandleDeleteIcon)
	e.GET("/shared_api/v1/icons/file/:category/:filename", RequestHandlers.HandleServeIconFile)

	// IP geolocation service (ip66.dev MMDB)
	e.GET("/shared_api/v1/ipdb/lookup", RequestHandlers.HandleIPLookup)
	e.GET("/shared_api/v1/ipdb/sync/status", RequestHandlers.HandleIPSyncStatus)
	e.POST("/shared_api/v1/ipdb/sync/trigger", RequestHandlers.HandleIPSyncTrigger)

	logger.Info("All routes registered", "use_kratos", useKratos)
}
