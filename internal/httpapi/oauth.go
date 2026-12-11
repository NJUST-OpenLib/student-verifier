package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/njust-store/student-verifier/internal/auth"
	"github.com/njust-store/student-verifier/internal/identity"
	"github.com/njust-store/student-verifier/internal/store"
)

const (
	// stateTTL 是授权状态的有效期，也是授权链接的可用时长。
	stateTTL = 10 * time.Minute
	// exchangeCodeTTL 是一次性换取码的有效期，只用于把令牌交给前端。
	exchangeCodeTTL = 60 * time.Second

	stateCachePrefix = "oauth:state:"
	codeCachePrefix  = "oauth:code:"
)

type loginURLResponse struct {
	AuthorizeURL string `json:"authorizeUrl"`
	ExpiresIn    int    `json:"expiresIn"`
}

// loginURL 生成账号中心授权地址，并登记一次性授权状态。
func (h *Handlers) loginURL(c *gin.Context) {
	state, err := randomHex(16)
	if err != nil {
		h.internalError(c, "生成授权状态失败", err)
		return
	}
	h.cache.Set(stateCachePrefix+state, true, stateTTL)

	respondOK(c, loginURLResponse{
		AuthorizeURL: h.authorizeURL(state),
		ExpiresIn:    int(stateTTL.Seconds()),
	})
}

// oauthCallback 接收账号中心回调，换取账号身份后跳回前端。
// 令牌不放进跳转地址，前端用一次性换取码取回。
func (h *Handlers) oauthCallback(c *gin.Context) {
	ctx := c.Request.Context()

	if providerErr := strings.TrimSpace(c.Query("error")); providerErr != "" {
		h.log.Warn("账号中心回调返回错误",
			"error", providerErr,
			"request_id", c.GetString(contextRequestID),
		)
		h.redirectWithError(c, "账号中心返回错误，请重新发起登录")
		return
	}

	state := strings.TrimSpace(c.Query("state"))
	code := strings.TrimSpace(c.Query("code"))
	if state == "" || code == "" {
		h.redirectWithError(c, "回调参数不完整，请重新发起登录")
		return
	}

	stateKey := stateCachePrefix + state
	if _, found := h.cache.Get(stateKey); !found {
		h.redirectWithError(c, "授权状态已失效，请重新发起登录")
		return
	}
	h.cache.Delete(stateKey)

	exchanger, ok := h.identity.(identity.OAuthProvider)
	if !ok {
		h.redirectWithError(c, "当前部署未启用账号中心登录")
		return
	}

	account, err := exchanger.ExchangeCode(ctx, code)
	if err != nil {
		h.log.Error("账号中心授权码换取失败",
			"error", err.Error(),
			"request_id", c.GetString(contextRequestID),
		)
		h.redirectWithError(c, "账号中心登录失败，请稍后重试")
		return
	}

	exchangeCode, err := randomHex(24)
	if err != nil {
		h.redirectWithError(c, "生成一次性换取码失败，请重新发起登录")
		return
	}
	h.cache.Set(codeCachePrefix+exchangeCode, account.Name, exchangeCodeTTL)

	h.writeAudit(ctx, "oauth_callback", "", clientIP(c), "casdoor_user="+account.Name)
	h.redirectTo(c, url.Values{"oauthCode": {exchangeCode}})
}

type oauthExchangeRequest struct {
	Code string `json:"code"`
}

type oauthExchangeResponse struct {
	Token            string       `json:"token"`
	TokenType        string       `json:"tokenType"`
	ExpiresAt        string       `json:"expiresAt"`
	Pending          bool         `json:"pending"`
	Student          *studentView `json:"student"`
	CasdoorUser      string       `json:"casdoorUser"`
	AccountCenterURL string       `json:"accountCenterUrl"`
}

// oauthExchange 用一次性换取码取回登录态。
// 已绑定学号的账号直接得到正式会话，未绑定的账号得到待补认证会话。
func (h *Handlers) oauthExchange(c *gin.Context) {
	ctx := c.Request.Context()

	var req oauthExchangeRequest
	if err := bindJSON(c, &req); err != nil {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}

	code := strings.TrimSpace(req.Code)
	if code == "" {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, "缺少一次性换取码")
		return
	}

	cacheKey := codeCachePrefix + code
	value, found := h.cache.Get(cacheKey)
	if !found {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, "换取码已失效，请重新发起登录")
		return
	}
	h.cache.Delete(cacheKey)

	casdoorUser, _ := value.(string)
	if casdoorUser == "" {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, "换取码已失效，请重新发起登录")
		return
	}

	profile, err := h.store.FindProfileByCasdoorUser(ctx, casdoorUser)
	if errors.Is(err, store.ErrProfileNotFound) {
		// 账号中心账号名可能与学号一致，按学号再查一次。
		profile, err = h.store.GetProfile(ctx, casdoorUser)
	}

	switch {
	case err == nil:
		if _, _, touchErr := h.store.UpsertProfile(ctx, profile.StudentID, profile.SchoolAccount, profile.Email, casdoorUser); touchErr != nil {
			h.log.Warn("更新登录时间失败",
				"student_id", profile.StudentID,
				"error", touchErr.Error(),
			)
		}
		h.respondBoundSession(c, ctx, profile, casdoorUser)

	case errors.Is(err, store.ErrProfileNotFound):
		token, expiresAt, issueErr := h.tokens.IssueSession(auth.Session{
			CasdoorUser: casdoorUser,
			Role:        auth.RolePending,
		}, h.settings.SessionTTL(ctx))
		if issueErr != nil {
			h.internalError(c, "签发登录态失败", issueErr)
			return
		}
		h.writeAudit(ctx, "oauth_login_pending", "", clientIP(c), "casdoor_user="+casdoorUser)
		respondOK(c, oauthExchangeResponse{
			Token:            token,
			TokenType:        "Bearer",
			ExpiresAt:        expiresAt.Format(time.RFC3339),
			Pending:          true,
			Student:          nil,
			CasdoorUser:      casdoorUser,
			AccountCenterURL: h.accountCenterURL(),
		})

	default:
		h.internalError(c, "读取学生档案失败", err)
	}
}

// respondBoundSession 为已绑定学号的账号签发正式会话。
func (h *Handlers) respondBoundSession(c *gin.Context, ctx context.Context, profile *store.Profile, casdoorUser string) {
	token, expiresAt, err := h.issueSession(ctx, profile.StudentID, casdoorUser)
	if err != nil {
		h.internalError(c, "签发登录态失败", err)
		return
	}

	view := h.studentView(profile, h.roleOf(profile.StudentID))
	h.writeAudit(ctx, "oauth_login", profile.StudentID, clientIP(c), "casdoor_user="+casdoorUser)
	respondOK(c, oauthExchangeResponse{
		Token:            token,
		TokenType:        "Bearer",
		ExpiresAt:        expiresAt.Format(time.RFC3339),
		Pending:          false,
		Student:          &view,
		CasdoorUser:      casdoorUser,
		AccountCenterURL: h.accountCenterURL(),
	})
}

// authorizeURL 拼接账号中心授权地址，state 由本服务生成并校验。
func (h *Handlers) authorizeURL(state string) string {
	values := url.Values{}
	values.Set("client_id", h.cfg.Casdoor.ClientID)
	values.Set("response_type", "code")
	values.Set("redirect_uri", h.callbackURL())
	values.Set("scope", "read")
	values.Set("state", state)
	return h.cfg.Casdoor.Endpoint + "/login/oauth/authorize?" + values.Encode()
}

// callbackURL 是账号中心回调地址，必须与账号中心应用登记的重定向地址一致。
func (h *Handlers) callbackURL() string {
	return h.cfg.PublicBaseURL + "/api/auth/callback"
}

func (h *Handlers) accountCenterURL() string {
	return h.cfg.Casdoor.Endpoint + "/account"
}

func (h *Handlers) redirectTo(c *gin.Context, query url.Values) {
	target := h.cfg.PublicBaseURL + "/"
	if encoded := query.Encode(); encoded != "" {
		target += "?" + encoded
	}
	c.Redirect(http.StatusFound, target)
}

func (h *Handlers) redirectWithError(c *gin.Context, message string) {
	h.redirectTo(c, url.Values{"oauthError": {message}})
}

func randomHex(size int) (string, error) {
	if size <= 0 {
		return "", errors.New("随机字节数必须大于 0")
	}
	buffer := make([]byte, size)
	if _, err := rand.Read(buffer); err != nil {
		return "", fmt.Errorf("生成随机串失败: %w", err)
	}
	return hex.EncodeToString(buffer), nil
}
