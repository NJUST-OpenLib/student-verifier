package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"net/mail"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/njust-store/student-verifier/internal/auth"
	"github.com/njust-store/student-verifier/internal/config"
	"github.com/njust-store/student-verifier/internal/db"
	"github.com/njust-store/student-verifier/internal/identity"
	mailer "github.com/njust-store/student-verifier/internal/mail"
	"github.com/njust-store/student-verifier/internal/schoolauth"
	"github.com/njust-store/student-verifier/internal/settings"
	"github.com/njust-store/student-verifier/internal/store"
	"github.com/patrickmn/go-cache"
)

const (
	purposeEmailVerify = "email_verify"

	maxLoginPerMinute   = 30
	maxPasswordPer10Min = 10
	maxCodePerHour      = 5
)

var studentIDPattern = regexp.MustCompile(`^[A-Za-z0-9]{4,32}$`)

// Mailer 抽象发信能力，便于测试注入替身。
type Mailer interface {
	Send(ctx context.Context, cfg settings.SMTPConfig, msg mailer.Message) error
}

// Handlers 持有全部依赖，所有 HTTP 处理器都是它的方法。
type Handlers struct {
	cfg        *config.Config
	log        *slog.Logger
	settings   *settings.Service
	store      *store.Store
	tokens     *auth.Issuer
	identity   identity.Provider
	sender     Mailer
	schoolAuth *schoolauth.Validator
	cache      *cache.Cache
	bindLocks  sync.Map
	startedAt  time.Time
}

func newHandlers(
	cfg *config.Config,
	log *slog.Logger,
	settingsService *settings.Service,
	dataStore *store.Store,
	issuer *auth.Issuer,
	provider identity.Provider,
	sender Mailer,
	validator *schoolauth.Validator,
) *Handlers {
	return &Handlers{
		cfg:        cfg,
		log:        log,
		settings:   settingsService,
		store:      dataStore,
		tokens:     issuer,
		identity:   provider,
		sender:     sender,
		schoolAuth: validator,
		cache:      cache.New(10*time.Minute, 20*time.Minute),
		startedAt:  time.Now(),
	}
}

type studentView struct {
	StudentID     string `json:"studentId"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"emailVerified"`
	Role          string `json:"role"`
}

type campusLoginResponse struct {
	Token            string      `json:"token"`
	TokenType        string      `json:"tokenType"`
	ExpiresAt        string      `json:"expiresAt"`
	IsNewUser        bool        `json:"isNewUser"`
	Student          studentView `json:"student"`
	AccountCenterURL string      `json:"accountCenterUrl"`
}

// campusLogin 核销学校系统 票据，静默建立账号并签发登录态。
func (h *Handlers) campusLogin(c *gin.Context) {
	ctx := c.Request.Context()

	if allowed, _ := h.hit("login:"+clientIP(c), maxLoginPerMinute, time.Minute); !allowed {
		respondError(c, http.StatusTooManyRequests, codeRateLimited, "登录请求过于频繁，请稍后再试")
		return
	}

	var req campusLoginInput
	if err := bindJSON(c, &req); err != nil {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}

	// 设备字段是可选登记信息：格式不合法时跳过登记，但绝不能因此挡住登录。
	// 单独的设备接口仍严格校验并返回 400。
	device, err := req.optionalDevice()
	if err != nil {
		h.log.Warn("忽略非法的可选设备字段",
			"error", err.Error(),
			"request_id", c.GetString(contextRequestID),
		)
		device = deviceRegistration{}
	}

	ticket, service, err := req.resolve()
	if err != nil {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}

	if _, err := schoolauth.ValidateServiceURL(service, h.settings.AllowedSchoolHosts(ctx)); err != nil {
		h.log.Warn("拒绝未授权的 service",
			"service", service,
			"ip", clientIP(c),
			"request_id", c.GetString(contextRequestID),
		)
		respondError(c, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}

	result, err := h.schoolAuth.Validate(ctx, ticket, service)
	if err != nil {
		if errors.Is(err, schoolauth.ErrInvalidTicket) {
			h.writeAudit(ctx, "campus_login_invalid_ticket", "", clientIP(c), "票据核销未通过")
			respondError(c, http.StatusUnauthorized, codeUnauthorized, "学校票据无效或已使用，请重新进入")
			return
		}
		h.log.Error("核销票据失败", "error", err.Error(), "request_id", c.GetString(contextRequestID))
		respondError(c, http.StatusBadGateway, codeUpstreamFailed, "统一身份认证服务暂时不可用")
		return
	}

	studentID := strings.TrimSpace(result.StudentID)
	if !studentIDPattern.MatchString(studentID) {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, "学号格式不正确")
		return
	}

	if err := h.store.ConsumeTicket(ctx, hashTicket(ticket, service), studentID, service, clientIP(c)); err != nil {
		if errors.Is(err, store.ErrTicketReused) {
			respondError(c, http.StatusConflict, codeConflict, "该票据已被使用，请重新进入")
			return
		}
		h.internalError(c, "记录票据失败", err)
		return
	}

	email := studentID + h.settings.EmailSuffix(ctx)
	displayName := pickDisplayName(result.Attributes, studentID)

	// 当前账号提示：优先本地待补认证令牌，其次用户中心官方访问令牌。
	// 携带任一凭证时直接把该账号绑定到本次票据的学号；两者同时出现时以本地令牌为准。
	var currentUID, currentCasdoor string
	if raw := bearerToken(c.GetHeader("Authorization")); raw != "" {
		if claims, parseErr := h.tokens.Parse(raw); parseErr == nil && claims.Role == auth.RolePending {
			currentUID = claims.UID
			currentCasdoor = claims.CasdoorUser
		}
	}
	if currentCasdoor == "" {
		if centerToken := strings.TrimSpace(c.GetHeader("X-UserCenter-Token")); centerToken != "" {
			verifier, ok := h.identity.(identity.UserCenterTokenVerifier)
			if !ok {
				respondError(c, http.StatusBadGateway, codeUpstreamFailed, "当前部署未启用用户中心令牌校验")
				return
			}
			account, verifyErr := verifier.VerifyUserCenterToken(ctx, centerToken)
			if verifyErr != nil {
				h.log.Warn("用户中心官方令牌校验失败",
					"error", verifyErr.Error(),
					"request_id", c.GetString(contextRequestID),
				)
				respondError(c, http.StatusUnauthorized, codeUnauthorized, "用户中心登录状态已失效，请重新登录")
				return
			}
			currentUID = account.ID
			currentCasdoor = account.Name
		}
	}
	if currentCasdoor != "" {
		outcome, bindErr := h.bindStudent(ctx, bindRequest{
			UID: currentUID, CasdoorUser: currentCasdoor, StudentID: studentID,
			Provider: store.ProviderCampusPassword, VerifiedBy: identity.VerifiedBySchoolAuth,
			Email: email, SchoolAccount: result.StudentID,
		})
		if bindErr != nil {
			h.respondBindError(c, bindErr)
			return
		}
		h.registerDevice(ctx, c, studentID, device)
		token, expiresAt, issueErr := h.issueBoundSession(ctx, outcome.UID, studentID, outcome.CasdoorUser)
		if issueErr != nil {
			h.internalError(c, "签发登录态失败", issueErr)
			return
		}
		h.writeAudit(ctx, "campus_login", studentID, clientIP(c), fmt.Sprintf("new_user=%t", outcome.Created))
		respondOK(c, campusLoginResponse{
			Token:            token,
			TokenType:        "Bearer",
			ExpiresAt:        expiresAt,
			IsNewUser:        outcome.Created,
			Student:          h.studentView(outcome.Profile, h.roleOf(studentID)),
			AccountCenterURL: h.accountCenterURL(),
		})
		return
	}

	// 常规未登录态：先看该学号是否已有档案与归属账号，命中则复用原账号。
	existing, lookupErr := h.store.GetProfile(ctx, studentID)
	if lookupErr != nil && !errors.Is(lookupErr, store.ErrProfileNotFound) {
		h.internalError(c, "读取学生档案失败", lookupErr)
		return
	}
	if existing != nil {
		h.ensureProfileUID(ctx, existing)
	}

	newAccount := false
	accountName := studentID
	var accountUID string
	if existing != nil && existing.UID != "" {
		accountUID = existing.UID
		if strings.TrimSpace(existing.CasdoorUser) != "" {
			accountName = existing.CasdoorUser
		} else if owner, ownerErr := h.store.GetUser(ctx, accountUID); ownerErr == nil && owner.CasdoorUser != "" {
			accountName = owner.CasdoorUser
		}
	} else {
		// 该学号尚无归属账号：确保账号中心账号存在，没有才按学号新建。
		created, _, ensureErr := h.identity.EnsureStudent(ctx, identity.Student{
			StudentID:   studentID,
			CasdoorUser: studentID,
			Email:       email,
			DisplayName: displayName,
			Tag:         identity.VerifiedTag,
		})
		if ensureErr != nil {
			h.log.Error("同步账号中心失败",
				"student_id", studentID,
				"error", ensureErr.Error(),
				"request_id", c.GetString(contextRequestID),
			)
			respondError(c, http.StatusBadGateway, codeUpstreamFailed, "账号中心暂时不可用，请稍后重试")
			return
		}
		newAccount = created
		account, accountErr := h.lookupAccount(ctx, accountName)
		if accountErr != nil {
			h.log.Error("读取账号标识失败",
				"student_id", studentID,
				"error", accountErr.Error(),
				"request_id", c.GetString(contextRequestID),
			)
			respondError(c, http.StatusBadGateway, codeUpstreamFailed, "账号中心暂时不可用，请稍后重试")
			return
		}
		accountUID = account.ID
	}

	outcome, bindErr := h.bindStudent(ctx, bindRequest{
		UID: accountUID, CasdoorUser: accountName, StudentID: studentID,
		Provider: store.ProviderCampusPassword, VerifiedBy: identity.VerifiedBySchoolAuth,
		Email: email, EmailVerified: existing != nil && existing.EmailVerified, SchoolAccount: result.StudentID,
	})
	if bindErr != nil {
		h.respondBindError(c, bindErr)
		return
	}

	// 档案写入成功后登记本次登录设备；失败只告警，不影响登录结果。
	h.registerDevice(ctx, c, studentID, device)

	token, expiresAt, err := h.issueBoundSession(ctx, outcome.UID, studentID, outcome.CasdoorUser)
	if err != nil {
		h.internalError(c, "签发登录态失败", err)
		return
	}

	response := campusLoginResponse{
		Token:            token,
		TokenType:        "Bearer",
		ExpiresAt:        expiresAt,
		IsNewUser:        newAccount,
		Student:          h.studentView(outcome.Profile, h.roleOf(studentID)),
		AccountCenterURL: h.accountCenterURL(),
	}

	h.writeAudit(ctx, "campus_login", studentID, clientIP(c), fmt.Sprintf("new_user=%t", newAccount))

	respondOK(c, response)
}

// profile 返回当前登录学生的档案。
// 待补认证会话没有学号，只返回账号中心账号与空档案标记。
func (h *Handlers) profile(c *gin.Context) {
	ctx := c.Request.Context()
	studentID := c.GetString(contextStudentID)
	casdoorUser := c.GetString(contextCasdoorUser)

	if c.GetString(contextRole) == auth.RolePending || studentID == "" {
		// 待补认证账号也可能已绑定微信 / QQ：两个键要与正式档案保持同一组，
		// 徽标才能如实展示，客户端也不必对缺键做特判。
		snapshot := h.accountSnapshot(c, casdoorUser)
		respondOK(c, map[string]any{
			"pending":     true,
			"student":     nil,
			"casdoorUser": casdoorUser,
			"account":     h.accountView(c, casdoorUser),
			"bindings": map[string]bool{
				"schoolBound": false,
				"emailBound":  false,
				"wechatBound": snapshot != nil && snapshot.WeChat != "",
				"qqBound":     snapshot != nil && snapshot.QQ != "",
			},
		})
		return
	}

	record, err := h.store.GetProfile(ctx, studentID)
	if err != nil {
		if errors.Is(err, store.ErrProfileNotFound) {
			respondError(c, http.StatusNotFound, codeNotFound, "学生档案不存在")
			return
		}
		h.internalError(c, "读取学生档案失败", err)
		return
	}

	account := h.casdoorAccount(c)
	if account == "" {
		account = record.CasdoorUser
	}
	// 社交绑定状态以账号中心为准，读取失败时按未绑定展示。
	snapshot := h.accountSnapshot(c, account)
	respondOK(c, map[string]any{
		"pending":     false,
		"student":     h.studentView(record, h.roleOf(studentID)),
		"casdoorUser": record.CasdoorUser,
		"account":     h.accountView(c, account),
		"bindings": map[string]bool{
			"schoolBound": record.SchoolAccount != "",
			"emailBound":  record.EmailVerified,
			"wechatBound": snapshot != nil && snapshot.WeChat != "",
			"qqBound":     snapshot != nil && snapshot.QQ != "",
		},
	})
}

// accountView 汇总账号中心的展示资料，账号中心不可用时降级为仅含外链信息。
func (h *Handlers) accountView(c *gin.Context, casdoorUser string) map[string]any {
	view := map[string]any{
		"centerUrl":         h.accountCenterURL(),
		"casdoorUser":       casdoorUser,
		"nickname":          "",
		"avatarUrl":         "",
		"hasCustomPassword": false,
	}

	snapshot := h.accountSnapshot(c, casdoorUser)
	if snapshot == nil {
		return view
	}

	view["nickname"] = snapshot.DisplayName
	view["avatarUrl"] = snapshot.AvatarURL
	view["hasCustomPassword"] = snapshot.HasCustomPassword()
	return view
}

type setPasswordRequest struct {
	Password        string `json:"password"`
	ConfirmPassword string `json:"confirmPassword"`
}

// setPassword 免旧密码为学生账号设置站内密码。
// 目标账号取当前会话的账号中心账号，校园直登建号的账号名即学号，两者一致。
func (h *Handlers) setPassword(c *gin.Context) {
	ctx := c.Request.Context()
	studentID := c.GetString(contextStudentID)
	target := h.casdoorAccount(c)
	if target == "" {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, "当前会话缺少账号中心标识")
		return
	}

	if allowed, _ := h.hit("pwd:"+studentID, maxPasswordPer10Min, 10*time.Minute); !allowed {
		respondError(c, http.StatusTooManyRequests, codeRateLimited, "操作过于频繁，请稍后再试")
		return
	}

	var req setPasswordRequest
	if err := bindJSON(c, &req); err != nil {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}
	if req.Password != req.ConfirmPassword {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, "两次输入的密码不一致")
		return
	}
	if err := validatePassword(req.Password, studentID); err != nil {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}

	if err := h.identity.SetPassword(ctx, target, req.Password); err != nil {
		h.log.Error("设置密码失败",
			"casdoor_user", target,
			"student_id", studentID,
			"error", err.Error(),
			"request_id", c.GetString(contextRequestID),
		)
		respondError(c, http.StatusBadGateway, codeUpstreamFailed, "账号中心暂时不可用，请稍后重试")
		return
	}

	// 密码写入成功后标记状态。标记失败不影响本次设密结果，
	// 只是下游应用暂时无法据此判断密码可用性，因此只记录告警。
	if editor, ok := h.identity.(identity.ProfileEditor); ok {
		if markErr := editor.MarkCustomPassword(ctx, target); markErr != nil {
			h.log.Warn("标记自定义密码状态失败",
				"casdoor_user", target,
				"error", markErr.Error(),
				"request_id", c.GetString(contextRequestID),
			)
		}
	}
	h.dropAccountCache(target)

	h.writeAudit(ctx, "password_set", studentID, clientIP(c), "")
	respondOK(c, map[string]any{
		"passwordSet": true,
		"message":     "站内密码已更新，可使用学号与密码登录账号中心",
	})
}

type sendCodeRequest struct {
	StudentID string `json:"studentId"`
	Email     string `json:"email"`
}

// resolveTargetStudent 解析本次操作针对的学号。
// 待补认证会话没有学号，必须由请求体提供；已绑定会话以令牌中的学号为准。
func (h *Handlers) resolveTargetStudent(c *gin.Context, bodyStudentID string) (string, bool, error) {
	sessionStudentID := c.GetString(contextStudentID)
	candidate := strings.TrimSpace(bodyStudentID)

	if c.GetString(contextRole) == auth.RolePending || sessionStudentID == "" {
		if candidate == "" {
			return "", true, errors.New("待补认证会话需要提供学号")
		}
		if !studentIDPattern.MatchString(candidate) {
			return "", true, errors.New("学号格式不正确")
		}
		return candidate, true, nil
	}

	if candidate != "" && candidate != sessionStudentID {
		return "", false, errors.New("学号与当前登录账号不一致")
	}
	return sessionStudentID, false, nil
}

// sendEmailCode 向学生教育邮箱发送验证码。
func (h *Handlers) sendEmailCode(c *gin.Context) {
	ctx := c.Request.Context()

	var req sendCodeRequest
	if err := bindJSON(c, &req); err != nil {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}

	studentID, _, err := h.resolveTargetStudent(c, req.StudentID)
	if err != nil {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}

	email := strings.ToLower(strings.TrimSpace(req.Email))
	if email == "" {
		email = strings.ToLower(studentID + h.settings.EmailSuffix(ctx))
	}
	if err := h.validateCampusEmail(c, studentID, email); err != nil {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}

	cooldown := h.settings.EmailCodeCooldown(ctx)
	if last, exists, err := h.store.LastCodeCreatedAt(ctx, studentID, purposeEmailVerify); err != nil {
		h.internalError(c, "读取发码记录失败", err)
		return
	} else if exists {
		if remaining := cooldown - time.Since(last); remaining > 0 {
			c.Header("Retry-After", fmt.Sprintf("%d", int(remaining.Seconds())+1))
			respondError(c, http.StatusTooManyRequests, codeRateLimited,
				fmt.Sprintf("发送过于频繁，请 %d 秒后再试", int(remaining.Seconds())+1))
			return
		}
	}

	if allowed, _ := h.hit("code:"+studentID, maxCodePerHour, time.Hour); !allowed {
		respondError(c, http.StatusTooManyRequests, codeRateLimited, "本小时发送次数已达上限，请稍后再试")
		return
	}

	code, err := generateCode()
	if err != nil {
		h.internalError(c, "生成验证码失败", err)
		return
	}

	ttl := h.settings.EmailCodeTTL(ctx)
	if _, err := h.store.CreateEmailCode(ctx, studentID, email, purposeEmailVerify, hashCode(code, studentID), time.Now().Add(ttl)); err != nil {
		h.internalError(c, "写入验证码失败", err)
		return
	}

	body := buildCodeEmail(code, int(ttl.Minutes()))
	if err := h.sender.Send(ctx, h.settings.SMTP(ctx), mailer.Message{
		To:      email,
		Subject: "南理工校园账号中心验证码",
		Body:    body,
	}); err != nil {
		h.log.Error("发送验证码邮件失败",
			"student_id", studentID,
			"error", err.Error(),
			"request_id", c.GetString(contextRequestID),
		)
		respondError(c, http.StatusBadGateway, codeUpstreamFailed, "邮件发送失败，请稍后重试")
		return
	}

	h.writeAudit(ctx, "email_code_sent", studentID, clientIP(c), "email="+maskEmail(email))
	respondOK(c, map[string]any{
		"expiresIn": int(ttl.Seconds()),
		"email":     maskEmail(email),
	})
}

type confirmCodeRequest struct {
	Code      string `json:"code"`
	StudentID string `json:"studentId"`
}

type confirmEmailResponse struct {
	EmailVerified bool         `json:"emailVerified"`
	Email         string       `json:"email"`
	CasdoorSynced bool         `json:"casdoorSynced"`
	Token         string       `json:"token,omitempty"`
	TokenType     string       `json:"tokenType,omitempty"`
	ExpiresAt     string       `json:"expiresAt,omitempty"`
	Student       *studentView `json:"student,omitempty"`
}

// confirmEmailCode 校验验证码并完成邮箱核验。
// 待补认证会话在校验通过后建立学号绑定，并返回升级后的会话令牌。
func (h *Handlers) confirmEmailCode(c *gin.Context) {
	ctx := c.Request.Context()

	var req confirmCodeRequest
	if err := bindJSON(c, &req); err != nil {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}
	code := strings.TrimSpace(req.Code)
	if len(code) != 6 || !isDigits(code) {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, "验证码为 6 位数字")
		return
	}

	studentID, pending, err := h.resolveTargetStudent(c, req.StudentID)
	if err != nil {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}

	record, err := h.store.LatestEmailCode(ctx, studentID, purposeEmailVerify)
	if err != nil {
		if errors.Is(err, store.ErrCodeNotFound) {
			respondError(c, http.StatusBadRequest, codeInvalidRequest, "请先获取验证码")
			return
		}
		h.internalError(c, "读取验证码失败", err)
		return
	}
	if record.Consumed {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, "验证码已使用，请重新获取")
		return
	}
	if record.Attempts >= h.settings.EmailCodeMaxAttempts(ctx) {
		respondError(c, http.StatusTooManyRequests, codeRateLimited, "校验次数过多，请重新获取验证码")
		return
	}

	expiresAt, err := db.ParseText(record.ExpiresAt)
	if err != nil || time.Now().After(expiresAt) {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, "验证码已过期，请重新获取")
		return
	}

	expected := hashCode(code, studentID)
	if subtle.ConstantTimeCompare([]byte(expected), []byte(record.CodeHash)) != 1 {
		if _, err := h.store.IncrementAttempts(ctx, record.ID); err != nil {
			h.log.Error("累加校验次数失败", "error", err.Error())
		}
		h.writeAudit(ctx, "email_code_mismatch", studentID, clientIP(c), "")
		respondError(c, http.StatusBadRequest, codeInvalidRequest, "验证码不正确")
		return
	}

	if err := h.store.ConsumeCode(ctx, record.ID); err != nil {
		if errors.Is(err, store.ErrCodeConsumed) {
			respondError(c, http.StatusBadRequest, codeInvalidRequest, "验证码已使用，请重新获取")
			return
		}
		h.internalError(c, "标记验证码失败", err)
		return
	}

	sessionCasdoor := strings.TrimSpace(c.GetString(contextCasdoorUser))

	if !pending {
		if err := h.store.MarkEmailVerified(ctx, studentID, record.Email); err != nil {
			h.internalError(c, "更新邮箱验证状态失败", err)
			return
		}
		synced := h.markVerified(ctx, firstNonEmpty(sessionCasdoor, studentID), studentID, identity.VerifiedByEduEmail)
		h.writeAudit(ctx, "email_verified", studentID, clientIP(c), "email="+maskEmail(record.Email))
		respondOK(c, confirmEmailResponse{
			EmailVerified: true,
			Email:         maskEmail(record.Email),
			CasdoorSynced: synced,
		})
		return
	}

	if sessionCasdoor == "" {
		respondError(c, http.StatusUnauthorized, codeUnauthorized, "登录状态已失效，请重新登录")
		return
	}

	outcome, bindErr := h.bindStudent(ctx, bindRequest{
		UID: c.GetString(contextUID), CasdoorUser: sessionCasdoor, StudentID: studentID,
		Provider: store.ProviderEduEmail, VerifiedBy: identity.VerifiedByEduEmail,
		Email: record.Email, EmailVerified: true,
	})
	if bindErr != nil {
		h.writeAudit(ctx, "email_bind_conflict", studentID, clientIP(c), "casdoor_user="+sessionCasdoor)
		h.respondBindError(c, bindErr)
		return
	}

	token, sessionExpiresAt, issueErr := h.issueBoundSession(ctx, outcome.UID, studentID, outcome.CasdoorUser)
	if issueErr != nil {
		h.internalError(c, "签发登录态失败", issueErr)
		return
	}

	view := h.studentView(outcome.Profile, h.roleOf(studentID))
	h.writeAudit(ctx, "email_bound", studentID, clientIP(c), "email="+maskEmail(record.Email))
	respondOK(c, confirmEmailResponse{
		EmailVerified: true,
		Email:         maskEmail(record.Email),
		CasdoorSynced: outcome.Synced,
		Token:         token,
		TokenType:     "Bearer",
		ExpiresAt:     sessionExpiresAt,
		Student:       &view,
	})
}

func (h *Handlers) studentView(profile *store.Profile, role string) studentView {
	return studentView{
		StudentID:     profile.StudentID,
		Email:         profile.Email,
		EmailVerified: profile.EmailVerified,
		Role:          role,
	}
}

func (h *Handlers) isAdmin(studentID string) bool {
	for _, candidate := range h.cfg.AdminStudentIDs {
		if candidate == studentID {
			return true
		}
	}
	return false
}

func (h *Handlers) validateCampusEmail(c *gin.Context, studentID, email string) error {
	suffix := h.settings.EmailSuffix(c.Request.Context())
	if !strings.HasSuffix(email, suffix) {
		return fmt.Errorf("仅支持 %s 教育邮箱", suffix)
	}
	address, err := mail.ParseAddress(email)
	if err != nil || !strings.EqualFold(address.Address, email) {
		return errors.New("邮箱格式不正确")
	}
	local := strings.TrimSuffix(email, suffix)
	if !strings.EqualFold(local, studentID) {
		return errors.New("邮箱账号必须与学号一致")
	}
	return nil
}

func (h *Handlers) writeAudit(ctx context.Context, event, studentID, ip, detail string) {
	if err := h.store.AppendAudit(ctx, event, studentID, ip, detail); err != nil {
		h.log.Warn("写审计日志失败", "event", event, "error", err.Error())
	}
}

func (h *Handlers) internalError(c *gin.Context, message string, err error) {
	h.log.Error(message,
		"error", err.Error(),
		"path", c.Request.URL.Path,
		"request_id", c.GetString(contextRequestID),
	)
	respondError(c, http.StatusInternalServerError, codeInternal, "服务内部错误，请稍后重试")
}

func validatePassword(password, studentID string) error {
	if len(password) < 8 || len(password) > 72 {
		return errors.New("密码长度需为 8 到 72 个字符")
	}
	if strings.ContainsAny(password, " \t\r\n") {
		return errors.New("密码不允许包含空白字符")
	}
	if strings.EqualFold(password, studentID) {
		return errors.New("密码不能与学号相同")
	}
	var hasLetter, hasDigit bool
	for _, r := range password {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
			hasLetter = true
		case r >= '0' && r <= '9':
			hasDigit = true
		}
	}
	if !hasLetter || !hasDigit {
		return errors.New("密码需同时包含字母与数字")
	}
	return nil
}

func generateCode() (string, error) {
	value, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return "", fmt.Errorf("生成验证码失败: %w", err)
	}
	return fmt.Sprintf("%06d", value.Int64()), nil
}

func hashCode(code, studentID string) string {
	sum := sha256.Sum256([]byte(code + "|" + studentID + "|" + purposeEmailVerify))
	return hex.EncodeToString(sum[:])
}

func hashTicket(ticket, service string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(ticket) + "|" + strings.TrimSpace(service)))
	return hex.EncodeToString(sum[:])
}

func isDigits(value string) bool {
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func maskEmail(email string) string {
	at := strings.IndexByte(email, '@')
	if at <= 0 {
		return "***"
	}
	return email[:1] + "***" + email[at:]
}

func pickDisplayName(attributes map[string]string, fallback string) string {
	for _, key := range []string{"cn", "name", "displayName", "display_name"} {
		if value := strings.TrimSpace(attributes[key]); value != "" {
			return value
		}
	}
	return fallback
}

func buildCodeEmail(code string, minutes int) string {
	return fmt.Sprintf(
		`<div style="font-family:system-ui,sans-serif;line-height:1.6;color:#111">
<p>你的验证码是：</p>
<p style="font-size:28px;font-weight:700;letter-spacing:6px">%s</p>
<p>%d 分钟内有效。若非本人操作，请忽略本邮件。</p>
</div>`, code, minutes)
}
