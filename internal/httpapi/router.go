package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/njust-store/student-verifier/internal/auth"
	"github.com/njust-store/student-verifier/internal/cas"
	"github.com/njust-store/student-verifier/internal/config"
	"github.com/njust-store/student-verifier/internal/identity"
	"github.com/njust-store/student-verifier/internal/settings"
	"github.com/njust-store/student-verifier/internal/store"
)

// Deps 汇聚路由所需的全部依赖。
type Deps struct {
	Config   *config.Config
	Logger   *slog.Logger
	Settings *settings.Service
	Store    *store.Store
	Tokens   *auth.Issuer
	Identity identity.Provider
	Mailer   Mailer
	CAS      *cas.Validator
	Version  string
}

// NewRouter 组装中间件与路由表。
func NewRouter(deps Deps) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)

	engine := gin.New()
	if err := engine.SetTrustedProxies([]string{"127.0.0.1", "::1"}); err != nil {
		deps.Logger.Warn("设置可信代理失败", "error", err.Error())
	}

	handlers := newHandlers(
		deps.Config,
		deps.Logger,
		deps.Settings,
		deps.Store,
		deps.Tokens,
		deps.Identity,
		deps.Mailer,
		deps.CAS,
	)

	engine.Use(
		requestIDMiddleware(),
		recoveryMiddleware(deps.Logger),
		handlers.requestLogger(),
		securityHeaders(),
		corsMiddleware(deps.Config.PublicBaseURL),
	)

	engine.GET("/healthz", handlers.healthz(deps.Version))
	engine.GET("/", handlers.index(deps.Version))

	api := engine.Group("/api")
	api.POST("/auth/campus-login", handlers.campusLogin)

	user := api.Group("/user", handlers.authRequired())
	user.GET("/profile", handlers.profile)
	user.POST("/set-password", handlers.setPassword)

	verify := api.Group("/verify/email", handlers.authRequired())
	verify.POST("/send", handlers.sendEmailCode)
	verify.POST("/confirm", handlers.confirmEmailCode)

	admin := api.Group("/admin", handlers.authRequired(), handlers.adminRequired())
	admin.GET("/settings", handlers.listSettings)
	admin.PUT("/settings", handlers.updateSettings)
	admin.GET("/settings/catalog", handlers.settingsCatalogHandler)
	admin.POST("/settings/smtp-test", handlers.testSMTP)
	admin.GET("/overview", handlers.adminOverview)

	engine.NoRoute(func(c *gin.Context) {
		respondError(c, http.StatusNotFound, codeNotFound, "接口不存在")
	})

	return engine
}

// healthz 返回服务与数据库连通状态，供探活与负载均衡使用。
func (h *Handlers) healthz(version string) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()

		if err := h.store.DB().PingContext(ctx); err != nil {
			h.log.Error("健康检查失败", "error", err.Error())
			c.JSON(http.StatusServiceUnavailable, envelope{
				OK:    false,
				Error: &errorBody{Code: "unhealthy", Message: "数据库不可用"},
			})
			return
		}

		c.JSON(http.StatusOK, envelope{
			OK: true,
			Data: map[string]any{
				"status":        "ok",
				"version":       version,
				"uptimeSeconds": int(time.Since(h.startedAt).Seconds()),
				"time":          time.Now().UTC().Format(time.RFC3339),
			},
		})
	}
}

// index 返回服务标识，便于部署后快速确认进程已启动。
func (h *Handlers) index(version string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.JSON(http.StatusOK, envelope{
			OK: true,
			Data: map[string]any{
				"service": "student-verifier",
				"version": version,
				"env":     h.cfg.AppEnv,
				"docs":    "/healthz",
			},
		})
	}
}
