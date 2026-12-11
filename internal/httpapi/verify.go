package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/njust-store/student-verifier/internal/auth"
	"github.com/njust-store/student-verifier/internal/identity"
	"github.com/njust-store/student-verifier/internal/schoolauth"
	"github.com/njust-store/student-verifier/internal/store"
)

// verifyResponse 是补认证成功后的响应。
// 补认证会改变会话身份，因此同时返回新令牌，调用方需覆盖旧令牌。
type verifyResponse struct {
	Token         string      `json:"token"`
	TokenType     string      `json:"tokenType"`
	ExpiresAt     string      `json:"expiresAt"`
	Student       studentView `json:"student"`
	CasdoorSynced bool        `json:"casdoorSynced"`
	IsNewUser     bool        `json:"isNewUser"`
}

// verifySchoolTicket 用学校票据补认证。
// 已绑定会话用于复核，待补认证会话用于建立学号与账号中心账号的绑定。
func (h *Handlers) verifySchoolTicket(c *gin.Context) {
	ctx := c.Request.Context()
	role := c.GetString(contextRole)
	sessionStudentID := c.GetString(contextStudentID)
	sessionCasdoorUser := c.GetString(contextCasdoorUser)

	if allowed, _ := h.hit("verifycas:"+clientIP(c), maxLoginPerMinute, time.Minute); !allowed {
		respondError(c, http.StatusTooManyRequests, codeRateLimited, "请求过于频繁，请稍后再试")
		return
	}

	var req ticketInput
	if err := bindJSON(c, &req); err != nil {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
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
			h.writeAudit(ctx, "cas_ticket_invalid", sessionStudentID, clientIP(c), "补认证票据核销未通过")
			respondError(c, http.StatusUnauthorized, codeUnauthorized, "学校票据无效或已使用，请重新进入")
			return
		}
		h.log.Error("补认证核销票据失败", "error", err.Error(), "request_id", c.GetString(contextRequestID))
		respondError(c, http.StatusBadGateway, codeUpstreamFailed, "统一身份认证服务暂时不可用")
		return
	}

	studentID := strings.TrimSpace(result.StudentID)
	if !studentIDPattern.MatchString(studentID) {
		respondError(c, http.StatusBadRequest, codeInvalidRequest, "学号格式不正确")
		return
	}

	// 已绑定会话的票据必须与当前学号一致，避免用他人票据改写绑定关系。
	if role != auth.RolePending && studentID != sessionStudentID {
		h.writeAudit(ctx, "cas_ticket_mismatch", sessionStudentID, clientIP(c), "票据学号="+studentID)
		respondError(c, http.StatusForbidden, codeForbidden, "票据对应的学号与当前登录账号不一致")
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

	casdoorUser := strings.TrimSpace(sessionCasdoorUser)
	if casdoorUser == "" {
		casdoorUser = studentID
	}

	email := studentID + h.settings.EmailSuffix(ctx)
	// 补认证会话本身已带账号中心账号名，建号时必须沿用它：
	// 留空会按学号另建账号，微信或 QQ 注册的学生就会分裂成两个账号。
	if _, _, ensureErr := h.identity.EnsureStudent(ctx, identity.Student{
		StudentID:   studentID,
		CasdoorUser: casdoorUser,
		Email:       email,
		DisplayName: pickDisplayName(result.Attributes, studentID),
		Tag:         identity.VerifiedTag,
	}); ensureErr != nil {
		h.log.Warn("补认证时补建学生账号失败，继续绑定",
			"student_id", studentID,
			"error", ensureErr.Error(),
			"request_id", c.GetString(contextRequestID),
		)
	}

	profile, created, err := h.store.BindStudentIdentity(ctx, store.BindingInput{
		StudentID:     studentID,
		CasdoorUser:   casdoorUser,
		SchoolAccount: result.StudentID,
		Email:         email,
	})
	if err != nil {
		if errors.Is(err, store.ErrCasdoorUserBound) {
			h.writeAudit(ctx, "cas_ticket_conflict", studentID, clientIP(c), "casdoor_user="+casdoorUser)
			respondError(c, http.StatusConflict, codeConflict, "该账号中心账号已绑定其他学号")
			return
		}
		h.internalError(c, "写入学号绑定失败", err)
		return
	}

	synced := h.markVerified(ctx, casdoorUser, studentID, identity.VerifiedBySchoolAuth)

	token, expiresAt, err := h.issueSession(ctx, studentID, casdoorUser)
	if err != nil {
		h.internalError(c, "签发登录态失败", err)
		return
	}

	h.writeAudit(ctx, "cas_ticket_bound", studentID, clientIP(c), "casdoor_user="+casdoorUser)
	respondOK(c, verifyResponse{
		Token:         token,
		TokenType:     "Bearer",
		ExpiresAt:     expiresAt.Format(time.RFC3339),
		Student:       h.studentView(profile, h.roleOf(studentID)),
		CasdoorSynced: synced,
		IsNewUser:     created,
	})
}

// issueSession 按学号签发正式会话，管理员自动带管理角色。
func (h *Handlers) issueSession(ctx context.Context, studentID, casdoorUser string) (string, time.Time, error) {
	return h.tokens.IssueSession(auth.Session{
		StudentID:   studentID,
		CasdoorUser: casdoorUser,
		Role:        h.roleOf(studentID),
	}, h.settings.SessionTTL(ctx))
}

// roleOf 返回学号对应的角色。
func (h *Handlers) roleOf(studentID string) string {
	if h.isAdmin(studentID) {
		return auth.RoleAdmin
	}
	return auth.RoleStudent
}

// markVerified 把核验结果回写账号中心，失败只告警不影响本地绑定。
// verifiedBy 只能取 identity.VerifiedBySchoolAuth 或 identity.VerifiedByEduEmail。
func (h *Handlers) markVerified(ctx context.Context, casdoorUser, studentID, verifiedBy string) bool {
	marker, ok := h.identity.(identity.VerifiedMarker)
	if !ok {
		return false
	}
	if err := marker.MarkVerified(ctx, casdoorUser, studentID, verifiedBy); err != nil {
		h.log.Warn("回写账号中心核验状态失败",
			"casdoor_user", casdoorUser,
			"student_id", studentID,
			"error", err.Error(),
		)
		return false
	}
	return true
}
