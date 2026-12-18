package httpapi

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/njust-store/student-verifier/internal/auth"
)

const (
	contextStudentID   = "studentID"
	contextUID         = "uid"
	contextScope       = "scope"
	contextRole        = "role"
	contextCasdoorUser = "casdoorUser"
	contextRequestID   = "requestID"
)

func requestIDMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := strings.TrimSpace(c.GetHeader("X-Request-Id"))
		if id == "" || len(id) > 64 {
			id = newRequestID()
		}
		c.Set(contextRequestID, id)
		c.Header("X-Request-Id", id)
		c.Next()
	}
}

func (h *Handlers) requestLogger() gin.HandlerFunc {
	return func(c *gin.Context) {
		started := time.Now()
		c.Next()

		h.log.Info("http 请求",
			"request_id", c.GetString(contextRequestID),
			"method", c.Request.Method,
			"path", c.Request.URL.Path,
			"status", c.Writer.Status(),
			"latency_ms", time.Since(started).Milliseconds(),
			"ip", clientIP(c),
			"student_id", c.GetString(contextStudentID),
		)
	}
}

func recoveryMiddleware(log interface {
	Error(string, ...any)
}) gin.HandlerFunc {
	return gin.CustomRecovery(func(c *gin.Context, recovered any) {
		log.Error("请求处理发生 panic",
			"request_id", c.GetString(contextRequestID),
			"path", c.Request.URL.Path,
		)
		respondError(c, http.StatusInternalServerError, codeInternal, "服务内部错误")
	})
}

func securityHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("X-Frame-Options", "DENY")
		c.Header("Referrer-Policy", "no-referrer")
		c.Header("Cache-Control", "no-store")
		c.Next()
	}
}

// corsMiddleware 按来源白名单回显跨域响应头。
//
// 只有命中允许列表的 Origin 才会拿到 Access-Control-Allow-* 头；不在列表里的
// 来源浏览器侧读不到响应。浏览器发来的 Origin 不带路径，因此比较时统一去掉
// 末尾斜杠并转小写，响应头里回显浏览器实际发来的那个值。
func corsMiddleware(allowedOrigins []string) gin.HandlerFunc {
	allowed := make(map[string]struct{}, len(allowedOrigins))
	for _, origin := range allowedOrigins {
		normalized := strings.ToLower(strings.TrimRight(strings.TrimSpace(origin), "/"))
		if normalized != "" {
			allowed[normalized] = struct{}{}
		}
	}
	return func(c *gin.Context) {
		c.Header("Vary", "Origin")
		requestOrigin := strings.TrimSpace(c.GetHeader("Origin"))
		if requestOrigin != "" {
			normalized := strings.ToLower(strings.TrimRight(requestOrigin, "/"))
			if _, ok := allowed[normalized]; ok {
				c.Header("Access-Control-Allow-Origin", requestOrigin)
				c.Header("Access-Control-Allow-Credentials", "true")
				// X-UserCenter-Token 由浏览器端校园直登跨域携带，必须在允许列表里，
				// 否则预检失败，浏览器会拦截带了官方访问令牌的 campus-login 请求。
				c.Header("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Request-Id, X-UserCenter-Token")
				c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
				c.Header("Access-Control-Max-Age", "600")
			}
		}
		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

// authRequired 校验 Bearer 令牌并把身份写入上下文。
func (h *Handlers) authRequired() gin.HandlerFunc {
	return func(c *gin.Context) {
		raw := bearerToken(c.GetHeader("Authorization"))
		if raw == "" {
			respondError(c, http.StatusUnauthorized, codeUnauthorized, "缺少登录凭证")
			return
		}
		claims, err := h.tokens.Parse(raw)
		if err != nil {
			respondError(c, http.StatusUnauthorized, codeUnauthorized, "登录状态已失效，请重新登录")
			return
		}
		c.Set(contextStudentID, claims.StudentID)
		c.Set(contextUID, claims.UID)
		c.Set(contextScope, claims.Scope)
		c.Set(contextRole, claims.Role)
		c.Set(contextCasdoorUser, claims.CasdoorUser)
		c.Next()
	}
}

// studentRequired 要求会话已完成学号绑定，bind_only 会话在此被拦截。
func (h *Handlers) studentRequired() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.GetString(contextRole) == auth.RolePending ||
			c.GetString(contextScope) == auth.ScopeBindOnly ||
			c.GetString(contextStudentID) == "" {
			respondError(c, http.StatusForbidden, codeNeedBindStudentID, "请先完成学号认证")
			return
		}
		c.Next()
	}
}

// adminRequired 在登录态基础上要求管理员角色。
func (h *Handlers) adminRequired() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.GetString(contextRole) != auth.RoleAdmin {
			respondError(c, http.StatusForbidden, codeForbidden, "需要管理员权限")
			return
		}
		c.Next()
	}
}

func bearerToken(header string) string {
	header = strings.TrimSpace(header)
	if header == "" {
		return ""
	}
	parts := strings.SplitN(header, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return ""
	}
	return strings.TrimSpace(parts[1])
}

func newRequestID() string {
	buffer := make([]byte, 8)
	if _, err := rand.Read(buffer); err != nil {
		return "req-fallback"
	}
	return hex.EncodeToString(buffer)
}

// hit 基于进程内缓存做计数限流，返回是否放行与当前计数。
func (h *Handlers) hit(key string, limit int, window time.Duration) (bool, int) {
	if count, err := h.cache.IncrementInt(key, 1); err == nil {
		return count <= limit, count
	}
	h.cache.Set(key, 1, window)
	return limit >= 1, 1
}
