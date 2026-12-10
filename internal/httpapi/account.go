package httpapi

import (
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/njust-store/student-verifier/internal/identity"
)

const (
	// accountCacheTTL 是账号中心资料的进程内缓存时长。
	// 账号中心是昵称与头像的唯一数据源，缓存只用于减少读放大。
	accountCacheTTL    = 5 * time.Minute
	accountCachePrefix = "acct:"

	maxNicknameRunes = 32
)

type updateNicknameRequest struct {
	Nickname string `json:"nickname"`
}

// updateNickname 修改昵称并写回账号中心。
// 昵称不落本地库，账号中心始终是唯一数据源。
func (h *Handlers) updateNickname(c *gin.Context) {
	ctx := c.Request.Context()

	casdoorUser := h.casdoorAccount(c)
	if casdoorUser == "" {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, "当前会话缺少账号中心标识")
		return
	}

	var req updateNicknameRequest
	if err := bindJSON(c, &req); err != nil {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}

	nickname, err := normalizeNickname(req.Nickname)
	if err != nil {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}

	editor, ok := h.identity.(identity.ProfileEditor)
	if !ok {
		respondError(c, http.StatusBadGateway, codeUpstreamFailed, "当前部署未启用账号中心资料同步")
		return
	}

	if err := editor.UpdateDisplayName(ctx, casdoorUser, nickname); err != nil {
		h.log.Error("写回昵称失败",
			"casdoor_user", casdoorUser,
			"error", err.Error(),
			"request_id", c.GetString(contextRequestID),
		)
		respondError(c, http.StatusBadGateway, codeUpstreamFailed, "昵称保存失败，请稍后重试")
		return
	}

	h.dropAccountCache(casdoorUser)
	h.writeAudit(ctx, "nickname_updated", c.GetString(contextStudentID), clientIP(c), "casdoor_user="+casdoorUser)

	respondOK(c, map[string]any{
		"nickname": nickname,
		"synced":   true,
	})
}

type loginRecord struct {
	Event     string `json:"event"`
	Method    string `json:"method"`
	ClientIP  string `json:"clientIp"`
	CreatedAt string `json:"createdAt"`
}

// loginHistory 返回当前学生的最近登录记录。
// 待补认证会话没有学号，返回空列表。
func (h *Handlers) loginHistory(c *gin.Context) {
	ctx := c.Request.Context()
	studentID := c.GetString(contextStudentID)

	entries, err := h.store.LoginHistoryByStudent(ctx, studentID, 10)
	if err != nil {
		h.internalError(c, "读取登录记录失败", err)
		return
	}

	items := make([]loginRecord, 0, len(entries))
	for _, entry := range entries {
		items = append(items, loginRecord{
			Event:     entry.Event,
			Method:    loginMethodOf(entry.Event),
			ClientIP:  entry.ClientIP,
			CreatedAt: entry.CreatedAt,
		})
	}

	respondOK(c, map[string]any{"items": items})
}

// loginMethodOf 把审计事件名映射为登录方式。
func loginMethodOf(event string) string {
	switch event {
	case "campus_login", "cas_ticket_bound":
		return "校园认证"
	case "oauth_login", "oauth_login_pending":
		return "账号中心"
	default:
		return event
	}
}

// normalizeNickname 校验并规范化昵称。
func normalizeNickname(raw string) (string, error) {
	nickname := strings.TrimSpace(raw)
	if nickname == "" {
		return "", errors.New("昵称不能为空")
	}
	if !utf8.ValidString(nickname) {
		return "", errors.New("昵称包含非法字符")
	}
	if utf8.RuneCountInString(nickname) > maxNicknameRunes {
		return "", errors.New("昵称最多 32 个字符")
	}
	for _, r := range nickname {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("昵称不允许包含控制字符")
		}
	}
	return nickname, nil
}

// casdoorAccount 取当前会话的账号中心账号名，缺失时回退为学号。
func (h *Handlers) casdoorAccount(c *gin.Context) string {
	if value := strings.TrimSpace(c.GetString(contextCasdoorUser)); value != "" {
		return value
	}
	return strings.TrimSpace(c.GetString(contextStudentID))
}

// accountSnapshot 读取账号中心资料，带进程内缓存。
// 账号中心不可用时返回 nil，由调用方降级展示。
func (h *Handlers) accountSnapshot(c *gin.Context, casdoorUser string) *identity.Account {
	if casdoorUser == "" {
		return nil
	}
	if cached, found := h.cache.Get(accountCachePrefix + casdoorUser); found {
		if account, ok := cached.(*identity.Account); ok {
			return account
		}
	}

	editor, ok := h.identity.(identity.ProfileEditor)
	if !ok {
		return nil
	}

	account, err := editor.Profile(c.Request.Context(), casdoorUser)
	if err != nil {
		h.log.Warn("读取账号中心资料失败，已降级展示",
			"casdoor_user", casdoorUser,
			"error", err.Error(),
			"request_id", c.GetString(contextRequestID),
		)
		return nil
	}
	if account != nil {
		h.cache.Set(accountCachePrefix+casdoorUser, account, accountCacheTTL)
	}
	return account
}

func (h *Handlers) dropAccountCache(casdoorUser string) {
	if casdoorUser == "" {
		return
	}
	h.cache.Delete(accountCachePrefix + casdoorUser)
}
