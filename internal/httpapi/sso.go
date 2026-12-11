package httpapi

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/njust-store/student-verifier/internal/store"
)

const (
	maxSSOTicketPerMinute = 10
	maxSSOExchangePerMin  = 60
)

type ssoClientRequest struct {
	ClientID      string `json:"clientId"`
	ClientIDSnake string `json:"client_id"`
}

func (r ssoClientRequest) id() string {
	if strings.TrimSpace(r.ClientID) != "" {
		return strings.TrimSpace(r.ClientID)
	}
	return strings.TrimSpace(r.ClientIDSnake)
}

// ssoIssueTicket 由已登录 App 调用，为指定下游服务签发一次性 ticket。
//
// ticket 明文只返回本次响应；服务端只保存 SHA-256 哈希。
func (h *Handlers) ssoIssueTicket(c *gin.Context) {
	if len(h.cfg.SSO.Clients) == 0 {
		respondError(c, http.StatusServiceUnavailable, "sso_not_configured", "SSO 票据服务未配置")
		return
	}
	studentID := c.GetString(contextStudentID)
	if allowed, _ := h.hit("sso-ticket:"+studentID, maxSSOTicketPerMinute, time.Minute); !allowed {
		respondError(c, http.StatusTooManyRequests, codeRateLimited, "票据申请过于频繁，请稍后再试")
		return
	}

	var req ssoClientRequest
	if err := bindJSON(c, &req); err != nil {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}
	clientID := req.id()
	client, ok := h.cfg.SSO.Clients[clientID]
	if !ok || clientID == "" {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, "未配置的下游服务")
		return
	}

	ticket, err := newSSOTicket()
	if err != nil {
		h.internalError(c, "生成 SSO 票据失败", err)
		return
	}
	hash := ssoTicketHash(ticket)
	expiresAt := time.Now().UTC().Add(h.cfg.SSO.TicketTTL)
	ctx := c.Request.Context()
	if err := h.store.InsertSSOTicket(ctx, hash, studentID, clientID, expiresAt); err != nil {
		h.internalError(c, "保存 SSO 票据失败", err)
		return
	}
	h.writeAudit(ctx, "sso_ticket_issued", studentID, clientIP(c), "client="+clientID)

	redirectURL := ""
	if client.RedirectURL != "" {
		redirectURL = strings.ReplaceAll(client.RedirectURL, "{ticket}", url.QueryEscape(ticket))
	}
	respondOK(c, map[string]any{
		"ticket":      ticket,
		"clientId":    clientID,
		"name":        client.Name,
		"expiresAt":   expiresAt.Format(time.RFC3339),
		"redirectUrl": redirectURL,
	})
}

// ssoClients 返回允许静默登录的下游服务列表（不含 secret）。
func (h *Handlers) ssoClients(c *gin.Context) {
	ids := make([]string, 0, len(h.cfg.SSO.Clients))
	for id := range h.cfg.SSO.Clients {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	items := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		client := h.cfg.SSO.Clients[id]
		items = append(items, map[string]any{
			"id":             id,
			"name":           client.Name,
			"hasRedirectUrl": client.RedirectURL != "",
		})
	}
	respondOK(c, map[string]any{"items": items})
}

// ssoExchange 是第三方服务端调用的票据核验端点。
//
// 与 canteen-review 既有契约兼容：
//
//	POST {"ticket":"...","client_id":"...","client_secret":"..."}
//	200  {"ok":true,"data":{"user_id":"...","nickname":"...","student_id":"..."}}
func (h *Handlers) ssoExchange(c *gin.Context) {
	if len(h.cfg.SSO.Clients) == 0 {
		respondError(c, http.StatusServiceUnavailable, "sso_not_configured", "SSO 票据服务未配置")
		return
	}
	if allowed, _ := h.hit("sso-exchange:"+clientIP(c), maxSSOExchangePerMin, time.Minute); !allowed {
		respondError(c, http.StatusTooManyRequests, codeRateLimited, "核验请求过于频繁")
		return
	}

	var req struct {
		Ticket            string `json:"ticket"`
		ClientID          string `json:"client_id"`
		ClientSecret      string `json:"client_secret"`
		ClientIDCamel     string `json:"clientId"`
		ClientSecretCamel string `json:"clientSecret"`
	}
	if err := bindJSON(c, &req); err != nil {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}
	clientID := strings.TrimSpace(req.ClientID)
	if clientID == "" {
		clientID = strings.TrimSpace(req.ClientIDCamel)
	}
	secret := req.ClientSecret
	if secret == "" {
		secret = req.ClientSecretCamel
	}
	ticket := strings.TrimSpace(req.Ticket)
	if clientID == "" || secret == "" || ticket == "" {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, "缺少 ticket/client_id/client_secret")
		return
	}

	client, ok := h.cfg.SSO.Clients[clientID]
	if !ok || subtle.ConstantTimeCompare([]byte(client.Secret), []byte(secret)) != 1 {
		respondError(c, http.StatusUnauthorized, "invalid_client", "客户端认证失败")
		return
	}

	studentID, err := h.store.ConsumeSSOTicket(c.Request.Context(), ssoTicketHash(ticket), clientID, time.Now().UTC())
	if err != nil {
		if err == store.ErrSSOTicketNotFound || err == store.ErrSSOTicketUsed || err == store.ErrSSOTicketExpired {
			respondError(c, http.StatusUnauthorized, "ticket_invalid", "票据无效、已过期或已被使用")
			return
		}
		h.internalError(c, "核验 SSO 票据失败", err)
		return
	}
	h.writeAudit(c.Request.Context(), "sso_ticket_exchanged", studentID, clientIP(c), "client="+clientID)

	respondOK(c, map[string]any{
		"user_id":    h.ssoUserID(studentID),
		"student_id": studentID,
		"nickname":   "",
		"verified":   true,
		"tag":        "verified_student",
	})
}

// ssoUserID 生成稳定、不可逆的对外用户标识，避免把学号明文当第三方 user_id。
func (h *Handlers) ssoUserID(studentID string) string {
	mac := hmac.New(sha256.New, []byte(h.cfg.SSO.UserIDSecret))
	mac.Write([]byte("student|" + studentID))
	return hex.EncodeToString(mac.Sum(nil))
}

func newSSOTicket() (string, error) {
	buffer := make([]byte, 32)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buffer), nil
}

func ssoTicketHash(ticket string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(ticket)))
	return hex.EncodeToString(sum[:])
}
