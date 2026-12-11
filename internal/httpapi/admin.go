package httpapi

import (
	"fmt"
	"net/http"
	"net/mail"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	mailer "github.com/njust-store/student-verifier/internal/mail"
	"github.com/njust-store/student-verifier/internal/settings"
)

type updateSettingsRequest struct {
	Items map[string]string `json:"items"`
}

// listSettings 返回全部运行期配置，密钥字段已脱敏。
func (h *Handlers) listSettings(c *gin.Context) {
	ctx := c.Request.Context()
	items, err := h.settings.Items(ctx)
	if err != nil {
		h.internalError(c, "读取配置失败", err)
		return
	}
	respondOK(c, map[string]any{
		"items":        items,
		"editableKeys": sortedKeys(h.settings.Keys()),
	})
}

// updateSettings 批量热更新配置，写入后立即生效。
func (h *Handlers) updateSettings(c *gin.Context) {
	ctx := c.Request.Context()

	var req updateSettingsRequest
	if err := bindJSON(c, &req); err != nil {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}
	if len(req.Items) == 0 {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, "没有需要更新的配置项")
		return
	}
	if len(req.Items) > 32 {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, "单次最多更新 32 个配置项")
		return
	}

	if err := h.settings.SetMany(ctx, req.Items); err != nil {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}

	keys := make([]string, 0, len(req.Items))
	for key := range req.Items {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	h.writeAudit(ctx, "settings_updated", c.GetString(contextStudentID), clientIP(c), strings.Join(keys, ","))

	items, err := h.settings.Items(ctx)
	if err != nil {
		h.internalError(c, "读取配置失败", err)
		return
	}
	respondOK(c, map[string]any{
		"items":   items,
		"updated": keys,
	})
}

type smtpTestRequest struct {
	To string `json:"to"`
}

// testSMTP 使用当前运行期配置发送一封测试邮件，验证配置是否可用。
func (h *Handlers) testSMTP(c *gin.Context) {
	ctx := c.Request.Context()

	var req smtpTestRequest
	if err := bindJSON(c, &req); err != nil {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}
	to := strings.TrimSpace(req.To)
	if to == "" {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, "收件人不能为空")
		return
	}
	address, err := mail.ParseAddress(to)
	if err != nil || address.Address != to {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, "收件人邮箱格式不正确")
		return
	}

	cfg := h.settings.SMTP(ctx)
	started := time.Now()
	if err := h.sender.Send(ctx, cfg, mailer.Message{
		To:      to,
		Subject: "南理工校园账号中心 SMTP 测试",
		Body:    fmt.Sprintf("<p>这是一封配置测试邮件，发送时间：%s。</p>", time.Now().Format(time.RFC3339)),
	}); err != nil {
		h.log.Error("SMTP 测试失败", "error", err.Error(), "request_id", c.GetString(contextRequestID))
		h.writeAudit(ctx, "smtp_test_failed", c.GetString(contextStudentID), clientIP(c), "mock="+boolText(cfg.Mock))
		respondError(c, http.StatusBadGateway, codeUpstreamFailed, "测试邮件发送失败，请检查服务器与授权码")
		return
	}

	h.writeAudit(ctx, "smtp_test", c.GetString(contextStudentID), clientIP(c), "mock="+boolText(cfg.Mock))
	respondOK(c, map[string]any{
		"sent":      true,
		"mock":      cfg.Mock,
		"latencyMs": time.Since(started).Milliseconds(),
	})
}

// adminOverview 返回后台概览数据。
func (h *Handlers) adminOverview(c *gin.Context) {
	ctx := c.Request.Context()

	students, err := h.store.CountStudents(ctx)
	if err != nil {
		h.internalError(c, "统计学生数量失败", err)
		return
	}
	since := time.Now().UTC().Add(-24 * time.Hour).Format(time.RFC3339)
	events, err := h.store.CountAuditSince(ctx, since)
	if err != nil {
		h.internalError(c, "统计审计事件失败", err)
		return
	}
	audits, err := h.store.RecentAudit(ctx, 20)
	if err != nil {
		h.internalError(c, "读取审计日志失败", err)
		return
	}

	smtpCfg := h.settings.SMTP(ctx)
	respondOK(c, map[string]any{
		"students":      students,
		"events24h":     events,
		"uptimeSeconds": int(time.Since(h.startedAt).Seconds()),
		"recentAudits":  audits,
		"config": map[string]any{
			"casBaseUrl":    h.settings.SchoolAuthBaseURL(ctx),
			"allowedHosts":  h.settings.AllowedSchoolHosts(ctx),
			"emailSuffix":   h.settings.EmailSuffix(ctx),
			"smtpHost":      smtpCfg.Host,
			"smtpPort":      smtpCfg.Port,
			"smtpUsername":  smtpCfg.Username,
			"smtpPassword":  boolText(smtpCfg.Password != ""),
			"smtpMock":      smtpCfg.Mock,
			"sessionHours":  int(h.settings.SessionTTL(ctx).Hours()),
			"codeTtlMinute": int(h.settings.EmailCodeTTL(ctx).Minutes()),
		},
	})
}

// settingsCatalog 提供键的中文说明，供后台渲染表单。
func settingsCatalog() []map[string]string {
	return []map[string]string{
		{"key": settings.KeySchoolAuthBaseURL, "label": "统一身份认证地址", "group": "学校系统"},
		{"key": settings.KeyAllowedSchoolHosts, "label": "允许核销的 service 域名", "group": "学校系统"},
		{"key": settings.KeyEmailSuffix, "label": "教育邮箱后缀", "group": "邮箱验证"},
		{"key": settings.KeyEmailCodeTTLMinutes, "label": "验证码有效期（分钟）", "group": "邮箱验证"},
		{"key": settings.KeyEmailCodeMaxAttempts, "label": "验证码最大校验次数", "group": "邮箱验证"},
		{"key": settings.KeyEmailCodeCooldownSecs, "label": "发码冷却（秒）", "group": "邮箱验证"},
		{"key": settings.KeySMTPHost, "label": "SMTP 服务器", "group": "SMTP"},
		{"key": settings.KeySMTPPort, "label": "SMTP 端口", "group": "SMTP"},
		{"key": settings.KeySMTPUsername, "label": "SMTP 账号", "group": "SMTP"},
		{"key": settings.KeySMTPPassword, "label": "SMTP 授权码", "group": "SMTP"},
		{"key": settings.KeySMTPFrom, "label": "发件人", "group": "SMTP"},
		{"key": settings.KeySMTPMockEnabled, "label": "Mock 发信（调试）", "group": "SMTP"},
		{"key": settings.KeySessionTTLHours, "label": "登录态有效期（小时）", "group": "会话"},
		{"key": settings.KeyTicketRetentionHours, "label": "票据记录保留（小时）", "group": "安全"},
	}
}

// settingsCatalogHandler 返回配置项说明。
func (h *Handlers) settingsCatalogHandler(c *gin.Context) {
	respondOK(c, map[string]any{"catalog": settingsCatalog()})
}

func sortedKeys(keys []string) []string {
	sorted := append([]string(nil), keys...)
	sort.Strings(sorted)
	return sorted
}

func boolText(value bool) string {
	if value {
		return "true"
	}
	return "false"
}
