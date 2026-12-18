package httpapi

import (
	"context"
	"encoding/json"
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
// 待补认证会话用于建立学号与账号的绑定；已绑定会话用不同学号核验时视为升学，
// 把新学号设为主学籍并归档原学籍。
func (h *Handlers) verifySchoolTicket(c *gin.Context) {
	ctx := c.Request.Context()
	role := c.GetString(contextRole)
	sessionStudentID := c.GetString(contextStudentID)
	sessionCasdoorUser := c.GetString(contextCasdoorUser)
	sessionUID := c.GetString(contextUID)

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

	if err := h.store.ConsumeTicket(ctx, hashTicket(ticket, service), studentID, service, clientIP(c)); err != nil {
		if errors.Is(err, store.ErrTicketReused) {
			respondError(c, http.StatusConflict, codeConflict, "该票据已被使用，请重新进入")
			return
		}
		h.internalError(c, "记录票据失败", err)
		return
	}

	email := studentID + h.settings.EmailSuffix(ctx)

	// 待补认证会话：票据即绑定凭证。
	if role == auth.RolePending {
		outcome, bindErr := h.bindStudent(ctx, bindRequest{
			UID: sessionUID, CasdoorUser: sessionCasdoorUser, StudentID: studentID,
			Provider: store.ProviderCampusPassword, VerifiedBy: identity.VerifiedBySchoolAuth,
			Email: email, SchoolAccount: result.StudentID,
		})
		if bindErr != nil {
			h.respondBindError(c, bindErr)
			return
		}
		token, expiresAt, issueErr := h.issueBoundSession(ctx, outcome.UID, studentID, outcome.CasdoorUser)
		if issueErr != nil {
			h.internalError(c, "签发登录态失败", issueErr)
			return
		}
		h.writeAudit(ctx, "cas_ticket_bound", studentID, clientIP(c), "casdoor_user="+outcome.CasdoorUser)
		respondOK(c, verifyResponse{
			Token:         token,
			TokenType:     "Bearer",
			ExpiresAt:     expiresAt,
			Student:       h.studentView(outcome.Profile, h.roleOf(studentID)),
			CasdoorSynced: outcome.Synced,
			IsNewUser:     outcome.Created,
		})
		return
	}

	// 已绑定会话：同号是复核，异号是升学换学号。
	if studentID != sessionStudentID {
		h.upgradeStudent(ctx, c, sessionUID, sessionStudentID, sessionCasdoorUser, studentID, email, result.StudentID)
		return
	}

	profile, err := h.store.GetProfile(ctx, studentID)
	if err != nil {
		if errors.Is(err, store.ErrProfileNotFound) {
			respondError(c, http.StatusNotFound, codeNotFound, "学生档案不存在")
			return
		}
		h.internalError(c, "读取学生档案失败", err)
		return
	}
	if err := h.store.RecordProfileLogin(ctx, studentID); err != nil {
		h.log.Warn("更新登录时间失败", "student_id", studentID, "error", err.Error())
	}
	if refreshed, getErr := h.store.GetProfile(ctx, studentID); getErr == nil {
		profile = refreshed
	}
	casdoorUser := firstNonEmpty(h.casdoorAccount(c), profile.CasdoorUser, studentID)
	synced := h.markVerified(ctx, casdoorUser, studentID, identity.VerifiedBySchoolAuth)
	token, expiresAt, issueErr := h.issueBoundSession(ctx, firstNonEmpty(sessionUID, profile.UID), studentID, casdoorUser)
	if issueErr != nil {
		h.internalError(c, "签发登录态失败", issueErr)
		return
	}
	h.writeAudit(ctx, "cas_ticket_bound", studentID, clientIP(c), "casdoor_user="+casdoorUser)
	respondOK(c, verifyResponse{
		Token:         token,
		TokenType:     "Bearer",
		ExpiresAt:     expiresAt,
		Student:       h.studentView(profile, h.roleOf(studentID)),
		CasdoorSynced: synced,
	})
}

// upgradeStudent 处理已登录用户用新学号票据升学：uid 不变，主学号切换，旧学号归档。
func (h *Handlers) upgradeStudent(ctx context.Context, c *gin.Context, sessionUID, oldStudentID, casdoorUser, newStudentID, email, schoolAccount string) {
	unlock := h.lockStudent(newStudentID)
	defer unlock()

	uid := strings.TrimSpace(sessionUID)
	if uid == "" {
		if account, err := h.lookupAccount(ctx, casdoorUser); err == nil {
			uid = account.ID
		}
	}
	if uid == "" {
		if current, err := h.store.GetProfile(ctx, oldStudentID); err == nil {
			uid = current.UID
		}
	}
	if uid == "" {
		h.internalError(c, "解析账号 uid 失败", errors.New("会话缺少 uid 且无法回填"))
		return
	}

	if occupied, err := h.store.GetProfile(ctx, newStudentID); err == nil {
		h.writeAudit(ctx, "upgrade_sid_conflict", oldStudentID, clientIP(c), "new_student_id="+newStudentID)
		if occupied.UID != uid {
			respondError(c, http.StatusConflict, codeStudentIDAlreadyBound, "新学号已被其他账号绑定")
			return
		}
		respondError(c, http.StatusConflict, codeStudentIDAlreadyBound, "新学号已绑定")
		return
	} else if !errors.Is(err, store.ErrProfileNotFound) {
		h.internalError(c, "检查新学号占用失败", err)
		return
	}

	newProfile, oldProfile, err := h.store.UpgradePrimaryProfile(ctx, uid, newStudentID, email, "master", casdoorUser)
	if err != nil {
		if errors.Is(err, store.ErrStudentIDBound) {
			respondError(c, http.StatusConflict, codeStudentIDAlreadyBound, "新学号已被其他账号绑定")
			return
		}
		if errors.Is(err, store.ErrProfileNotFound) {
			respondError(c, http.StatusForbidden, codeForbidden, "当前账号没有可升级的学籍档案")
			return
		}
		h.internalError(c, "升级学号失败", err)
		return
	}

	synced := true
	if upgrader, ok := h.identity.(identity.StudentUpgrader); ok {
		if err := upgrader.RecordStudentUpgrade(ctx, casdoorUser, newStudentID, oldProfile.StudentID); err != nil {
			synced = false
			h.log.Warn("同步账号中心升学属性失败",
				"casdoor_user", casdoorUser,
				"error", err.Error(),
			)
		}
	} else {
		synced = false
	}
	if err := h.store.AddIdentity(ctx, uid, store.ProviderCampusPassword, newStudentID); err != nil {
		h.log.Warn("登记新学号登录方式失败", "error", err.Error())
	}
	detail, _ := json.Marshal(map[string]any{
		"old_student_id": oldProfile.StudentID,
		"new_student_id": newStudentID,
		"old_status":     oldProfile.Status,
		"uid":            uid,
		"school_account": schoolAccount,
	})
	_ = h.store.AppendIdentityAudit(ctx, store.IdentityAudit{
		Action:     store.IdentityActionUpgradeSID,
		FromUID:    uid,
		ToUID:      uid,
		Provider:   store.ProviderCampusPassword,
		Identifier: newStudentID,
		StudentID:  newStudentID,
		DetailJSON: string(detail),
	})

	token, expiresAt, issueErr := h.issueBoundSession(ctx, uid, newStudentID, casdoorUser)
	if issueErr != nil {
		h.internalError(c, "签发登录态失败", issueErr)
		return
	}
	h.writeAudit(ctx, "student_id_upgraded", newStudentID, clientIP(c), "old_student_id="+oldStudentID)
	respondOK(c, verifyResponse{
		Token:         token,
		TokenType:     "Bearer",
		ExpiresAt:     expiresAt,
		Student:       h.studentView(newProfile, h.roleOf(newStudentID)),
		CasdoorSynced: synced,
	})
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
