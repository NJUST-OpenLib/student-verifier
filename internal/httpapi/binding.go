package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/njust-store/student-verifier/internal/auth"
	"github.com/njust-store/student-verifier/internal/identity"
	mailer "github.com/njust-store/student-verifier/internal/mail"
	"github.com/njust-store/student-verifier/internal/store"
)

// oauthLogin 是 OAuth 回调暂存的账号信息，避免换取阶段再查一次账号中心。
type oauthLogin struct {
	Name   string
	ID     string
	WeChat string
	QQ     string
}

// bindRequest 描述一次把当前登录账号绑定到学号的操作。
type bindRequest struct {
	UID         string
	CasdoorUser string
	StudentID   string
	// Provider 是本次绑定登记的登录方式：campus_password 或 edu_email。
	Provider       string
	VerifiedBy     string
	Email          string
	EmailVerified  bool
	SchoolAccount  string
	ClientIP       string
	AuditDetailRaw string
}

// bindOutcome 是绑定完成后的归属账号信息。
type bindOutcome struct {
	Profile     *store.Profile
	UID         string
	CasdoorUser string
	Created     bool
	Merged      bool
	MergedFrom  string
	Synced      bool
}

// lockStudent 按学号串行化绑定操作，防止并发合并或抢绑。
func (h *Handlers) lockStudent(studentID string) func() {
	value, _ := h.bindLocks.LoadOrStore(studentID, &sync.Mutex{})
	mutex := value.(*sync.Mutex)
	mutex.Lock()
	return mutex.Unlock
}

// lookupAccount 读取账号中心账号快照（含内部 Id 与社交绑定）。
func (h *Handlers) lookupAccount(ctx context.Context, casdoorUser string) (*identity.Account, error) {
	if strings.TrimSpace(casdoorUser) == "" {
		return nil, errors.New("读取账号中心账号缺少账号名")
	}
	editor, ok := h.identity.(identity.ProfileEditor)
	if !ok {
		return nil, errors.New("当前部署未启用账号中心资料读取")
	}
	account, err := editor.Profile(ctx, casdoorUser)
	if err != nil {
		return nil, fmt.Errorf("读取账号中心账号失败: %w", err)
	}
	if account == nil || account.Name == "" {
		return nil, errors.New("读取账号中心账号失败: 账号不存在")
	}
	return account, nil
}

// attachLoginIdentities 把账号中心快照中的微信 / QQ 绑定登记到本地映射表。
func (h *Handlers) attachLoginIdentities(ctx context.Context, uid string, account *identity.Account) {
	if account == nil || strings.TrimSpace(uid) == "" {
		return
	}
	for provider, value := range map[string]string{
		store.ProviderWeChat: account.WeChat,
		store.ProviderQQ:     account.QQ,
	} {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if err := h.store.AddIdentity(ctx, uid, provider, value); err != nil {
			h.log.Warn("登记社交登录方式失败",
				"provider", provider,
				"uid", uid,
				"error", err.Error(),
			)
		}
	}
}

// resolveOAuthLogin 把账号中心登录结果映射为本地 uid。
// 查找只按账号中心用户 Id 与账号名进行，绝不把账号名当学号反查档案。
func (h *Handlers) resolveOAuthLogin(ctx context.Context, login oauthLogin) (*store.User, *identity.Account, error) {
	name := strings.TrimSpace(login.Name)
	if name == "" {
		return nil, nil, errors.New("账号中心账号名为空")
	}
	account := &identity.Account{ID: strings.TrimSpace(login.ID), Name: name, WeChat: login.WeChat, QQ: login.QQ}
	if account.ID == "" {
		looked, err := h.lookupAccount(ctx, name)
		if err != nil {
			return nil, nil, err
		}
		account = looked
	}
	if strings.TrimSpace(account.ID) == "" {
		return nil, nil, errors.New("账号中心未返回账号标识")
	}

	// 先按已登记的社交登录方式归并到既有 uid，再按账号中心用户 Id 查找。
	var user *store.User
	for provider, identifier := range map[string]string{
		store.ProviderWeChat: account.WeChat,
		store.ProviderQQ:     account.QQ,
	} {
		if strings.TrimSpace(identifier) == "" {
			continue
		}
		if existing, findErr := h.store.FindUserByIdentity(ctx, provider, identifier); findErr == nil {
			user = existing
			break
		} else if !errors.Is(findErr, store.ErrUserNotFound) {
			return nil, nil, findErr
		}
	}
	if user == nil {
		var err error
		user, err = h.store.EnsurePendingUser(ctx, account.ID, name)
		if err != nil {
			return nil, nil, err
		}
	}
	for i := 0; i < 3 && user.Status == store.UserStatusMerged && user.MergedInto != ""; i++ {
		next, getErr := h.store.GetUser(ctx, user.MergedInto)
		if getErr != nil {
			return nil, nil, fmt.Errorf("读取合并目标账号失败: %w", getErr)
		}
		user = next
	}
	h.attachLoginIdentities(ctx, user.UID, account)
	return user, account, nil
}

// ensureProfileUID 为尚未回填 uid 的存量档案按账号名尽力回填 uid。
func (h *Handlers) ensureProfileUID(ctx context.Context, profile *store.Profile) {
	if profile == nil || profile.UID != "" || strings.TrimSpace(profile.CasdoorUser) == "" {
		return
	}
	account, err := h.lookupAccount(ctx, profile.CasdoorUser)
	if err != nil || strings.TrimSpace(account.ID) == "" {
		return
	}
	if err := h.store.SetProfileUID(ctx, profile.StudentID, account.ID); err != nil {
		h.log.Warn("回填档案 uid 失败", "student_id", profile.StudentID, "error", err.Error())
		return
	}
	if _, err := h.store.EnsureUserWithStatus(ctx, account.ID, profile.CasdoorUser, store.UserStatusActive); err != nil {
		h.log.Warn("回填账号记录失败", "student_id", profile.StudentID, "error", err.Error())
	}
	h.attachLoginIdentities(ctx, account.ID, account)
	profile.UID = account.ID
}

// bindStudent 把当前登录账号绑定到学号。
//
// 返回的归属账号可能是当前账号，也可能是原学号持有人（发生账号合并时）。
// 规则：
//   - 学号空闲：绑定到当前账号并激活；
//   - 学号属于其他账号：若原账号已绑定同类型社交登录方式则拒绝（防抢绑），
//     否则把当前账号的登录方式与社交绑定并入原账号，当前账号标记 merged；
//   - 当前账号已绑定其他学号：拒绝。
func (h *Handlers) bindStudent(ctx context.Context, req bindRequest) (*bindOutcome, error) {
	studentID := strings.TrimSpace(req.StudentID)
	if studentID == "" {
		return nil, errors.New("学号不能为空")
	}
	unlock := h.lockStudent(studentID)
	defer unlock()

	account, err := h.lookupAccount(ctx, req.CasdoorUser)
	if err != nil {
		return nil, err
	}
	uid := strings.TrimSpace(account.ID)
	if uid == "" {
		uid = strings.TrimSpace(req.UID)
	}
	if uid == "" {
		return nil, errors.New("账号中心未返回账号标识")
	}

	currentUser, err := h.store.EnsurePendingUser(ctx, uid, req.CasdoorUser)
	if err != nil {
		return nil, err
	}
	// 当前账号已被合并过：一律回到目标账号。
	for i := 0; i < 3 && currentUser.Status == store.UserStatusMerged && currentUser.MergedInto != ""; i++ {
		next, getErr := h.store.GetUser(ctx, currentUser.MergedInto)
		if getErr != nil {
			return nil, fmt.Errorf("读取合并目标账号失败: %w", getErr)
		}
		currentUser = next
	}
	uid = currentUser.UID
	accountForBinding := account
	if currentUser.CasdoorUser != account.Name {
		accountForBinding = &identity.Account{ID: uid, Name: currentUser.CasdoorUser}
	}
	h.attachLoginIdentities(ctx, uid, accountForBinding)

	existing, err := h.store.GetProfile(ctx, studentID)
	if err != nil && !errors.Is(err, store.ErrProfileNotFound) {
		return nil, err
	}
	if err == nil {
		h.ensureProfileUID(ctx, existing)
	}

	// 分支 B：学号已归属其他账号。
	if existing != nil && existing.UID != "" && existing.UID != uid {
		return h.mergeIntoExistingStudent(ctx, req, studentID, currentUser, accountForBinding, existing)
	}

	// 分支 A 与同一账号重复认证：绑定到当前账号。
	return h.bindToCurrentAccount(ctx, req, studentID, currentUser, existing)
}

func (h *Handlers) bindToCurrentAccount(ctx context.Context, req bindRequest, studentID string, user *store.User, existing *store.Profile) (*bindOutcome, error) {
	uid := user.UID
	if user.Status == store.UserStatusDisabled {
		return nil, errors.New("账号已停用")
	}
	// 该账号若已拥有其他主学号，不允许通过普通绑定再挂一个学号。
	otherPrimary, err := h.store.GetPrimaryProfileByUID(ctx, uid)
	if err != nil && !errors.Is(err, store.ErrProfileNotFound) {
		return nil, err
	}
	if otherPrimary != nil && otherPrimary.StudentID != studentID {
		return nil, store.ErrAccountHasPrimary
	}

	email := strings.TrimSpace(req.Email)
	profile, created, err := h.store.BindProfile(ctx, store.ProfileBinding{
		StudentID:     studentID,
		UID:           uid,
		CasdoorUser:   user.CasdoorUser,
		SchoolAccount: req.SchoolAccount,
		Email:         email,
		EmailVerified: req.EmailVerified,
	})
	if err != nil {
		return nil, err
	}

	fallbackEmail := studentID + h.settings.EmailSuffix(ctx)
	if _, _, err := h.identity.EnsureStudent(ctx, identity.Student{
		StudentID:   studentID,
		CasdoorUser: user.CasdoorUser,
		Email:       firstNonEmpty(email, fallbackEmail),
		DisplayName: studentID,
		Tag:         identity.VerifiedTag,
	}); err != nil {
		return nil, err
	}
	synced := h.markVerified(ctx, user.CasdoorUser, studentID, req.VerifiedBy)

	if _, err := h.store.EnsureUserWithStatus(ctx, uid, user.CasdoorUser, store.UserStatusActive); err != nil {
		return nil, err
	}
	if req.Provider != "" {
		identifier := studentID
		if req.Provider == store.ProviderEduEmail {
			identifier = email
		}
		if err := h.store.AddIdentity(ctx, uid, req.Provider, identifier); err != nil {
			return nil, err
		}
	}
	audit := store.IdentityAudit{
		Action:     store.IdentityActionBind,
		ToUID:      uid,
		Provider:   req.Provider,
		Identifier: firstNonEmpty(email, studentID),
		StudentID:  studentID,
		DetailJSON: `{"source":"` + req.VerifiedBy + `"}`,
	}
	if err := h.store.AppendIdentityAudit(ctx, audit); err != nil {
		return nil, err
	}
	return &bindOutcome{
		Profile:     profile,
		UID:         uid,
		CasdoorUser: user.CasdoorUser,
		Created:     created,
		Synced:      synced,
	}, nil
}

func (h *Handlers) mergeIntoExistingStudent(ctx context.Context, req bindRequest, studentID string, currentUser *store.User, account *identity.Account, existing *store.Profile) (*bindOutcome, error) {
	uid := currentUser.UID
	if currentUser.Status == store.UserStatusActive {
		return nil, store.ErrAccountHasPrimary
	}

	targetUser, err := h.store.GetUser(ctx, existing.UID)
	if errors.Is(err, store.ErrUserNotFound) {
		targetUser, err = h.store.EnsureUserWithStatus(ctx, existing.UID, existing.CasdoorUser, store.UserStatusActive)
	}
	if err != nil {
		return nil, err
	}

	// 防抢绑：目标账号已绑定同类型社交登录方式时拒绝覆盖。
	if account != nil {
		if strings.TrimSpace(account.WeChat) != "" {
			bound, hasErr := h.store.HasIdentityProvider(ctx, targetUser.UID, store.ProviderWeChat)
			if hasErr != nil {
				return nil, hasErr
			}
			if bound {
				return nil, store.ErrStudentIDBound
			}
		}
		if strings.TrimSpace(account.QQ) != "" {
			bound, hasErr := h.store.HasIdentityProvider(ctx, targetUser.UID, store.ProviderQQ)
			if hasErr != nil {
				return nil, hasErr
			}
			if bound {
				return nil, store.ErrStudentIDBound
			}
		}
	}

	identities, err := h.store.ListIdentities(ctx, uid)
	if err != nil {
		return nil, err
	}
	backup := map[string]any{
		"temp_uid":           uid,
		"temp_casdoor_user":  currentUser.CasdoorUser,
		"temp_status":        currentUser.Status,
		"temp_created_at":    currentUser.CreatedAt,
		"target_uid":         targetUser.UID,
		"target_casdoor":     targetUser.CasdoorUser,
		"student_id":         studentID,
		"provider":           req.Provider,
		"email":              req.Email,
		"wechat":             account.WeChat,
		"qq":                 account.QQ,
		"identities":         identities,
		"account_properties": account.Properties,
	}
	detail, err := json.Marshal(backup)
	if err != nil {
		return nil, fmt.Errorf("序列化合并备份失败: %w", err)
	}
	audit := store.IdentityAudit{
		Action:     store.IdentityActionMerge,
		FromUID:    uid,
		ToUID:      targetUser.UID,
		Provider:   req.Provider,
		Identifier: studentID,
		StudentID:  studentID,
		DetailJSON: string(detail),
	}
	// 先落审计备份，再动账号中心，保证中途失败可人工恢复。
	if err := h.store.AppendIdentityAudit(ctx, audit); err != nil {
		return nil, fmt.Errorf("写入合并审计失败: %w", err)
	}

	merger, ok := h.identity.(identity.AccountMerger)
	if !ok {
		return nil, errors.New("当前部署未启用账号合并")
	}

	if err := merger.DetachForMerge(ctx, currentUser.CasdoorUser); err != nil {
		return nil, err
	}
	if err := h.store.MoveIdentities(ctx, uid, targetUser.UID); err != nil {
		return nil, err
	}
	if account != nil && (strings.TrimSpace(account.WeChat) != "" || strings.TrimSpace(account.QQ) != "") {
		if err := merger.AttachSocial(ctx, targetUser.CasdoorUser, account.WeChat, account.QQ); err != nil {
			return nil, err
		}
	}
	synced := h.markVerified(ctx, targetUser.CasdoorUser, studentID, req.VerifiedBy)

	if err := h.store.SetUserStatus(ctx, uid, store.UserStatusMerged, targetUser.UID); err != nil {
		return nil, err
	}
	profile, _, err := h.store.BindProfile(ctx, store.ProfileBinding{
		StudentID:     studentID,
		UID:           targetUser.UID,
		CasdoorUser:   targetUser.CasdoorUser,
		SchoolAccount: req.SchoolAccount,
		Email:         req.Email,
		EmailVerified: req.EmailVerified,
	})
	if err != nil {
		return nil, err
	}
	if delErr := merger.DeleteAccount(ctx, currentUser.CasdoorUser); delErr != nil {
		h.log.Warn("删除临时账号失败，已保留 merged 标记",
			"uid", uid,
			"casdoor_user", currentUser.CasdoorUser,
			"error", delErr.Error(),
		)
	}
	go h.notifyBindingChange(studentID, firstNonEmpty(req.Email, studentID+h.settings.EmailSuffix(ctx)))
	return &bindOutcome{
		Profile:     profile,
		UID:         targetUser.UID,
		CasdoorUser: targetUser.CasdoorUser,
		Created:     false,
		Merged:      true,
		MergedFrom:  uid,
		Synced:      synced,
	}, nil
}

// notifyBindingChange 合并发生后向学号教育邮箱发送安全提醒，失败只告警。
func (h *Handlers) notifyBindingChange(studentID, email string) {
	if strings.TrimSpace(email) == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	body := fmt.Sprintf(
		`<div style="font-family:system-ui,sans-serif;line-height:1.6;color:#111">
<p>你的学号 %s 刚完成一次登录方式合并：本次登录的账号中心账号已并入原有账号，临时账号已停用。</p>
<p>如非本人操作，请立即联系管理员。</p>
</div>`, studentID)
	if err := h.sender.Send(ctx, h.settings.SMTP(ctx), mailer.Message{
		To:      email,
		Subject: "学号绑定变更提醒",
		Body:    body,
	}); err != nil {
		h.log.Warn("发送绑定变更提醒失败", "student_id", studentID, "error", err.Error())
	}
}

// respondBindError 把绑定错误映射为统一响应。
func (h *Handlers) respondBindError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, store.ErrStudentIDBound), errors.Is(err, store.ErrIdentityBound):
		respondError(c, http.StatusConflict, codeStudentIDAlreadyBound, "该学号已绑定其他账号或同类型登录方式")
	case errors.Is(err, store.ErrAccountHasPrimary), errors.Is(err, store.ErrCasdoorUserBound):
		respondError(c, http.StatusConflict, codeConflict, "该账号中心账号已绑定其他学号")
	default:
		h.log.Error("账号绑定失败",
			"error", err.Error(),
			"request_id", c.GetString(contextRequestID),
		)
		respondError(c, http.StatusBadGateway, codeUpstreamFailed, "账号中心暂时不可用，请稍后重试")
	}
}

// issueBoundSession 为已绑定学号的账号签发正式会话。
func (h *Handlers) issueBoundSession(ctx context.Context, uid, studentID, casdoorUser string) (string, string, error) {
	token, expiresAt, err := h.tokens.IssueSession(auth.Session{
		UID:         uid,
		StudentID:   studentID,
		CasdoorUser: casdoorUser,
		Role:        h.roleOf(studentID),
		Scope:       auth.ScopeFull,
	}, h.settings.SessionTTL(ctx))
	if err != nil {
		return "", "", err
	}
	return token, expiresAt.Format(time.RFC3339), nil
}

// issuePendingSession 为未绑定学号的账号签发 bind_only 受限会话。
func (h *Handlers) issuePendingSession(ctx context.Context, uid, casdoorUser string) (string, string, error) {
	token, expiresAt, err := h.tokens.IssueSession(auth.Session{
		UID:         uid,
		CasdoorUser: casdoorUser,
		Role:        auth.RolePending,
		Scope:       auth.ScopeBindOnly,
	}, h.settings.SessionTTL(ctx))
	if err != nil {
		return "", "", err
	}
	return token, expiresAt.Format(time.RFC3339), nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// BackfillLegacyUIDs 在启动时为尚未回填 uid 的存量档案补齐 uid 与账号记录。
// 账号中心不可用时只告警，不阻断启动；未回填的档案会在下次绑定或启动时再尝试。
func BackfillLegacyUIDs(ctx context.Context, dataStore *store.Store, provider identity.Provider, log *slog.Logger) {
	profiles, err := dataStore.ListProfilesWithoutUID(ctx)
	if err != nil {
		log.Warn("读取待回填 uid 的档案失败", "error", err.Error())
		return
	}
	if len(profiles) == 0 {
		return
	}
	editor, ok := provider.(identity.ProfileEditor)
	if !ok {
		return
	}
	filled := 0
	for _, profile := range profiles {
		if strings.TrimSpace(profile.CasdoorUser) == "" {
			continue
		}
		account, err := editor.Profile(ctx, profile.CasdoorUser)
		if err != nil || account == nil || strings.TrimSpace(account.ID) == "" {
			log.Warn("存量档案回填 uid 失败，将在下次登录时重试",
				"student_id", profile.StudentID,
				"casdoor_user", profile.CasdoorUser,
			)
			continue
		}
		if err := dataStore.SetProfileUID(ctx, profile.StudentID, account.ID); err != nil {
			log.Warn("回填档案 uid 失败", "student_id", profile.StudentID, "error", err.Error())
			continue
		}
		if _, err := dataStore.EnsureUserWithStatus(ctx, account.ID, profile.CasdoorUser, store.UserStatusActive); err != nil {
			log.Warn("回填账号记录失败", "student_id", profile.StudentID, "error", err.Error())
		}
		for providerKey, identifier := range map[string]string{
			store.ProviderWeChat: account.WeChat,
			store.ProviderQQ:     account.QQ,
		} {
			if strings.TrimSpace(identifier) == "" {
				continue
			}
			if err := dataStore.AddIdentity(ctx, account.ID, providerKey, identifier); err != nil {
				log.Warn("回填社交登录方式失败", "student_id", profile.StudentID, "provider", providerKey)
			}
		}
		filled++
	}
	if filled > 0 {
		log.Info("已回填存量档案 uid", "count", filled)
	}
}

// CleanupPendingUsers 清理创建超过 48 小时仍未绑定学号的账号：
// 先删除账号中心的临时账号，再删除本地记录。清理失败只告警，下次继续。
func CleanupPendingUsers(ctx context.Context, log *slog.Logger, dataStore *store.Store, provider identity.Provider, now func() time.Time) int {
	if now == nil {
		now = time.Now
	}
	cutoff := now().UTC().Add(-48 * time.Hour).Format(time.RFC3339)
	users, err := dataStore.ListExpiredPendingUsers(ctx, cutoff, 100)
	if err != nil {
		log.Warn("读取超期待核验账号失败", "error", err.Error())
		return 0
	}
	merger, _ := provider.(identity.AccountMerger)
	removed := 0
	for _, user := range users {
		if merger != nil {
			if err := merger.DeleteAccount(ctx, user.CasdoorUser); err != nil {
				log.Warn("清理临时账号失败，保留本地记录待下次重试",
					"uid", user.UID,
					"casdoor_user", user.CasdoorUser,
					"error", err.Error(),
				)
				continue
			}
		}
		ok, err := dataStore.PurgePendingUser(ctx, user.UID)
		if err != nil {
			log.Warn("清理本地待核验账号失败", "uid", user.UID, "error", err.Error())
			continue
		}
		if ok {
			removed++
			_ = dataStore.AppendIdentityAudit(ctx, store.IdentityAudit{
				Action:     store.IdentityActionCleanup,
				FromUID:    user.UID,
				Identifier: user.CasdoorUser,
				DetailJSON: `{"reason":"pending_verify_expired"}`,
			})
		}
	}
	return removed
}
