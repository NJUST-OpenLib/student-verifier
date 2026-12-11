package httpapi

import (
	"context"
	"io/fs"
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
	// Assets 是内嵌前端资源，为空时根路径返回服务标识 JSON。
	Assets fs.FS
}

// NewRouter 组装中间件与路由表。
func NewRouter(deps Deps) *gin.Engine {
	engine, _ := newEngine(deps)
	return engine
}

// newEngine 返回路由引擎与处理器实例，处理器实例供测试注入一次性状态。
func newEngine(deps Deps) (*gin.Engine, *Handlers) {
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
	if deps.Assets != nil {
		engine.GET("/", handlers.indexPage(deps.Assets))
	} else {
		engine.GET("/", handlers.index(deps.Version))
	}

	api := engine.Group("/api")
	api.POST("/auth/campus-login", handlers.campusLogin)
	api.GET("/auth/login-url", handlers.loginURL)
	api.GET("/auth/callback", handlers.oauthCallback)
	api.POST("/auth/oauth-exchange", handlers.oauthExchange)
	// 第三方服务端核验一次性 ticket；客户端凭 secret 调用，不接 Bearer。
	api.POST("/auth/sso/exchange", handlers.ssoExchange)

	user := api.Group("/user", handlers.authRequired())
	user.GET("/profile", handlers.profile)
	user.POST("/nickname", handlers.updateNickname)
	user.GET("/login-history", handlers.loginHistory)
	user.POST("/set-password", handlers.studentRequired(), handlers.setPassword)
	user.GET("/devices", handlers.studentRequired(), handlers.listDevices)
	user.POST("/devices", handlers.studentRequired(), handlers.upsertDevice)
	user.DELETE("/devices/:id", handlers.studentRequired(), handlers.deleteDevice)

	sso := api.Group("/auth/sso", handlers.authRequired())
	sso.POST("/ticket", handlers.studentRequired(), handlers.ssoIssueTicket)
	sso.GET("/clients", handlers.studentRequired(), handlers.ssoClients)

	verify := api.Group("/verify", handlers.authRequired())
	verify.POST("/cas/ticket", handlers.verifyCASTicket)
	verify.POST("/email/send", handlers.sendEmailCode)
	verify.POST("/email/confirm", handlers.confirmEmailCode)

	admin := api.Group("/admin", handlers.authRequired(), handlers.adminRequired())
	admin.GET("/settings", handlers.listSettings)
	admin.PUT("/settings", handlers.updateSettings)
	admin.GET("/settings/catalog", handlers.settingsCatalogHandler)
	admin.POST("/settings/smtp-test", handlers.testSMTP)
	admin.GET("/overview", handlers.adminOverview)

	engine.NoRoute(func(c *gin.Context) {
		respondError(c, http.StatusNotFound, codeNotFound, "接口不存在")
	})

	return engine, handlers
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
