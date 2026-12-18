package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/njust-store/student-verifier/internal/db"
)

// 账号状态。uid 是账号中心用户 Id（OIDC 令牌 sub），在本库中不可变。
const (
	UserStatusPendingVerify = "pending_verify"
	UserStatusActive        = "active"
	UserStatusMerged        = "merged"
	UserStatusDisabled      = "disabled"
)

// 登录方式（user_identities.provider）。
const (
	ProviderWeChat         = "wechat"
	ProviderQQ             = "qq"
	ProviderCampusPassword = "campus_password"
	ProviderEduEmail       = "edu_email"
)

// 身份审计动作（identity_audit_logs.action）。
const (
	IdentityActionBind       = "bind"
	IdentityActionMerge      = "merge"
	IdentityActionUpgradeSID = "upgrade_sid"
	IdentityActionUnbind     = "unbind"
	IdentityActionCleanup    = "clean_pending"
)

// User 是账号中心账号在本库的主记录。
type User struct {
	UID         string
	CasdoorUser string
	Status      string
	MergedInto  string
	CreatedAt   string
	UpdatedAt   string
}

// Identity 是一条登录方式绑定。
type Identity struct {
	ID         int64
	UID        string
	Provider   string
	Identifier string
	BoundAt    string
}

// IdentityAudit 记录一次账号绑定、合并或学号升级的关键字段。
// detail_json 保存操作前的凭证备份，用于失败时人工恢复。
type IdentityAudit struct {
	ID         int64
	Action     string
	FromUID    string
	ToUID      string
	Provider   string
	Identifier string
	StudentID  string
	DetailJSON string
	CreatedAt  string
}

const userColumns = `uid, casdoor_user, status, merged_into, created_at, updated_at`

func scanUser(scanner interface{ Scan(...any) error }) (*User, error) {
	var user User
	if err := scanner.Scan(&user.UID, &user.CasdoorUser, &user.Status, &user.MergedInto, &user.CreatedAt, &user.UpdatedAt); err != nil {
		return nil, err
	}
	return &user, nil
}

// GetUser 按 uid 读取账号记录。
func (s *Store) GetUser(ctx context.Context, uid string) (*User, error) {
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return nil, ErrUserNotFound
	}
	user, err := scanUser(s.db.QueryRowContext(ctx,
		`SELECT `+userColumns+` FROM users WHERE uid = ?`, uid))
	if err != nil {
		if isNoRows(err) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("读取账号记录失败: %w", err)
	}
	return user, nil
}

// GetUserByCasdoorUser 按账号中心账号名读取账号记录。
func (s *Store) GetUserByCasdoorUser(ctx context.Context, casdoorUser string) (*User, error) {
	casdoorUser = strings.TrimSpace(casdoorUser)
	if casdoorUser == "" {
		return nil, ErrUserNotFound
	}
	user, err := scanUser(s.db.QueryRowContext(ctx,
		`SELECT `+userColumns+` FROM users WHERE casdoor_user = ?`, casdoorUser))
	if err != nil {
		if isNoRows(err) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("读取账号记录失败: %w", err)
	}
	return user, nil
}

// FindUserByIdentity 按 (provider, identifier) 查找已登记的登录方式归属账号。
func (s *Store) FindUserByIdentity(ctx context.Context, provider, identifier string) (*User, error) {
	provider = strings.TrimSpace(provider)
	identifier = strings.TrimSpace(identifier)
	if provider == "" || identifier == "" {
		return nil, ErrUserNotFound
	}
	user, err := scanUser(s.db.QueryRowContext(ctx,
		`SELECT u.uid, u.casdoor_user, u.status, u.merged_into, u.created_at, u.updated_at
		 FROM user_identities i JOIN users u ON u.uid = i.uid
		 WHERE i.provider = ? AND i.identifier = ? LIMIT 1`, provider, identifier))
	if err != nil {
		if isNoRows(err) {
			return nil, ErrUserNotFound
		}
		return nil, fmt.Errorf("按登录方式查询账号失败: %w", err)
	}
	return user, nil
}

// EnsurePendingUser 按 uid 建立或读取待核验账号记录。
// 同一 uid 已存在时直接返回；账号名冲突时返回既有记录，由调用方以返回值 uid 为准。
func (s *Store) EnsurePendingUser(ctx context.Context, uid, casdoorUser string) (*User, error) {
	uid = strings.TrimSpace(uid)
	casdoorUser = strings.TrimSpace(casdoorUser)
	if uid == "" || casdoorUser == "" {
		return nil, errors.New("账号 uid 与账号名均不能为空")
	}

	if existing, err := s.GetUser(ctx, uid); err == nil {
		return existing, nil
	} else if !errors.Is(err, ErrUserNotFound) {
		return nil, err
	}
	if existing, err := s.GetUserByCasdoorUser(ctx, casdoorUser); err == nil {
		return existing, nil
	} else if !errors.Is(err, ErrUserNotFound) {
		return nil, err
	}

	now := db.NowText()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO users (uid, casdoor_user, status, merged_into, created_at, updated_at)
		 VALUES (?, ?, ?, '', ?, ?)`,
		uid, casdoorUser, UserStatusPendingVerify, now, now,
	)
	if err != nil {
		if isUniqueViolation(err) {
			if existing, getErr := s.GetUser(ctx, uid); getErr == nil {
				return existing, nil
			}
			if existing, getErr := s.GetUserByCasdoorUser(ctx, casdoorUser); getErr == nil {
				return existing, nil
			}
		}
		return nil, fmt.Errorf("写入账号记录失败: %w", err)
	}
	return s.GetUser(ctx, uid)
}

// EnsureUserWithStatus 按 uid 写入或更新账号记录的状态。
func (s *Store) EnsureUserWithStatus(ctx context.Context, uid, casdoorUser, status string) (*User, error) {
	uid = strings.TrimSpace(uid)
	casdoorUser = strings.TrimSpace(casdoorUser)
	if uid == "" || casdoorUser == "" {
		return nil, errors.New("账号 uid 与账号名均不能为空")
	}
	now := db.NowText()
	if existing, err := s.GetUser(ctx, uid); err == nil {
		if existing.CasdoorUser != casdoorUser && existing.CasdoorUser == "" {
			_, _ = s.db.ExecContext(ctx, `UPDATE users SET casdoor_user = ?, updated_at = ? WHERE uid = ?`, casdoorUser, now, uid)
		}
		if status != "" && existing.Status != status {
			if _, err := s.db.ExecContext(ctx,
				`UPDATE users SET status = ?, merged_into = '', updated_at = ? WHERE uid = ?`,
				status, now, uid,
			); err != nil {
				return nil, fmt.Errorf("更新账号状态失败: %w", err)
			}
		}
		return s.GetUser(ctx, uid)
	} else if !errors.Is(err, ErrUserNotFound) {
		return nil, err
	}

	_, err := s.db.ExecContext(ctx,
		`INSERT INTO users (uid, casdoor_user, status, merged_into, created_at, updated_at)
		 VALUES (?, ?, ?, '', ?, ?)`,
		uid, casdoorUser, status, now, now,
	)
	if err != nil {
		if isUniqueViolation(err) {
			return s.GetUserByCasdoorUser(ctx, casdoorUser)
		}
		return nil, fmt.Errorf("写入账号记录失败: %w", err)
	}
	return s.GetUser(ctx, uid)
}

// SetUserStatus 更新账号状态，可用于激活、停用或合并标记。
func (s *Store) SetUserStatus(ctx context.Context, uid, status, mergedInto string) error {
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return errors.New("uid 不能为空")
	}
	var result sql.Result
	var err error
	if status == UserStatusMerged {
		// 清空被合并账号的账号名，释放 users.casdoor_user 唯一索引，
		// 避免账号中心日后自动新建同名账号时被误认领到合并前的旧记录。
		result, err = s.db.ExecContext(ctx,
			`UPDATE users SET status = ?, merged_into = ?, casdoor_user = '', updated_at = ? WHERE uid = ?`,
			status, strings.TrimSpace(mergedInto), db.NowText(), uid,
		)
	} else {
		result, err = s.db.ExecContext(ctx,
			`UPDATE users SET status = ?, merged_into = ?, updated_at = ? WHERE uid = ?`,
			status, strings.TrimSpace(mergedInto), db.NowText(), uid,
		)
	}
	if err != nil {
		return fmt.Errorf("更新账号状态失败: %w", err)
	}
	if affected, err := result.RowsAffected(); err == nil && affected == 0 {
		return ErrUserNotFound
	}
	return nil
}

// ListExpiredPendingUsers 返回创建早于 before 且仍未完成学籍绑定的账号。
func (s *Store) ListExpiredPendingUsers(ctx context.Context, before string, limit int) ([]User, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+userColumns+` FROM users
		 WHERE status = ? AND created_at < ?
		 ORDER BY created_at ASC LIMIT ?`,
		UserStatusPendingVerify, before, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("查询待清理账号失败: %w", err)
	}
	defer rows.Close()

	users := make([]User, 0, limit)
	for rows.Next() {
		user, scanErr := scanUser(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("读取待清理账号失败: %w", scanErr)
		}
		users = append(users, *user)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历待清理账号失败: %w", err)
	}
	return users, nil
}

// PurgePendingUser 删除一条仍处于 pending_verify 的账号记录及其登录方式。
// 状态已变化的账号不会被删除，返回 false。
func (s *Store) PurgePendingUser(ctx context.Context, uid string) (bool, error) {
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return false, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("开启事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `DELETE FROM user_identities WHERE uid = ?`, uid); err != nil {
		return false, fmt.Errorf("清理账号登录方式失败: %w", err)
	}
	result, err := tx.ExecContext(ctx,
		`DELETE FROM users WHERE uid = ? AND status = ?`, uid, UserStatusPendingVerify,
	)
	if err != nil {
		return false, fmt.Errorf("清理待核验账号失败: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("读取清理结果失败: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("提交清理事务失败: %w", err)
	}
	return affected > 0, nil
}

// AddIdentity 追加一条登录方式绑定。
// 同一 (provider, identifier) 已归属其他 uid 时返回 ErrIdentityBound。
func (s *Store) AddIdentity(ctx context.Context, uid, provider, identifier string) error {
	uid = strings.TrimSpace(uid)
	provider = strings.TrimSpace(provider)
	identifier = strings.TrimSpace(identifier)
	if uid == "" || provider == "" || identifier == "" {
		return nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开启事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var owner string
	switch err := tx.QueryRowContext(ctx,
		`SELECT uid FROM user_identities WHERE provider = ? AND identifier = ?`,
		provider, identifier,
	).Scan(&owner); {
	case err == nil:
		if owner != uid {
			return ErrIdentityBound
		}
		return nil
	case !isNoRows(err):
		return fmt.Errorf("检查登录方式占用失败: %w", err)
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO user_identities (uid, provider, identifier, bound_at) VALUES (?, ?, ?, ?)`,
		uid, provider, identifier, db.NowText(),
	); err != nil {
		if isUniqueViolation(err) {
			return ErrIdentityBound
		}
		return fmt.Errorf("写入登录方式失败: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交登录方式失败: %w", err)
	}
	return nil
}

// HasIdentityProvider 判断账号是否已绑定某一种登录方式。
func (s *Store) HasIdentityProvider(ctx context.Context, uid, provider string) (bool, error) {
	uid = strings.TrimSpace(uid)
	provider = strings.TrimSpace(provider)
	if uid == "" || provider == "" {
		return false, nil
	}
	var one int
	err := s.db.QueryRowContext(ctx,
		`SELECT 1 FROM user_identities WHERE uid = ? AND provider = ? LIMIT 1`,
		uid, provider,
	).Scan(&one)
	if err != nil {
		if isNoRows(err) {
			return false, nil
		}
		return false, fmt.Errorf("查询登录方式失败: %w", err)
	}
	return true, nil
}

// ListIdentities 返回账号的全部登录方式。
func (s *Store) ListIdentities(ctx context.Context, uid string) ([]Identity, error) {
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return []Identity{}, nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, uid, provider, identifier, bound_at FROM user_identities WHERE uid = ? ORDER BY id`,
		uid,
	)
	if err != nil {
		return nil, fmt.Errorf("查询登录方式失败: %w", err)
	}
	defer rows.Close()

	identities := make([]Identity, 0, 4)
	for rows.Next() {
		var identity Identity
		if err := rows.Scan(&identity.ID, &identity.UID, &identity.Provider, &identity.Identifier, &identity.BoundAt); err != nil {
			return nil, fmt.Errorf("读取登录方式失败: %w", err)
		}
		identities = append(identities, identity)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历登录方式失败: %w", err)
	}
	return identities, nil
}

// MoveIdentities 把 fromUID 名下的登录方式全部改挂到 toUID。
// 目标已持有同一 (provider, identifier) 时保留目标记录并删除来源重复项。
func (s *Store) MoveIdentities(ctx context.Context, fromUID, toUID string) error {
	fromUID = strings.TrimSpace(fromUID)
	toUID = strings.TrimSpace(toUID)
	if fromUID == "" || toUID == "" || fromUID == toUID {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开启事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, `SELECT id, provider, identifier FROM user_identities WHERE uid = ?`, fromUID)
	if err != nil {
		return fmt.Errorf("读取来源登录方式失败: %w", err)
	}
	type row struct {
		id         int64
		provider   string
		identifier string
	}
	items := make([]row, 0, 4)
	for rows.Next() {
		var item row
		if err := rows.Scan(&item.id, &item.provider, &item.identifier); err != nil {
			rows.Close()
			return fmt.Errorf("读取来源登录方式失败: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("遍历来源登录方式失败: %w", err)
	}
	rows.Close()

	for _, item := range items {
		var existingUID string
		switch err := tx.QueryRowContext(ctx,
			`SELECT uid FROM user_identities WHERE provider = ? AND identifier = ?`,
			item.provider, item.identifier,
		).Scan(&existingUID); {
		case err == nil:
			if existingUID == toUID {
				if _, err := tx.ExecContext(ctx, `DELETE FROM user_identities WHERE id = ?`, item.id); err != nil {
					return fmt.Errorf("清理重复登录方式失败: %w", err)
				}
				continue
			}
			if existingUID != fromUID {
				return ErrIdentityBound
			}
		case !isNoRows(err):
			return fmt.Errorf("检查登录方式占用失败: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE user_identities SET uid = ?, bound_at = ? WHERE id = ?`,
			toUID, db.NowText(), item.id); err != nil {
			return fmt.Errorf("迁移登录方式失败: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交登录方式迁移失败: %w", err)
	}
	return nil
}

// AppendIdentityAudit 写入一条身份变更审计，detailJSON 用于备份迁移前凭证。
func (s *Store) AppendIdentityAudit(ctx context.Context, entry IdentityAudit) error {
	if strings.TrimSpace(entry.Action) == "" {
		return errors.New("审计动作不能为空")
	}
	if strings.TrimSpace(entry.DetailJSON) == "" {
		entry.DetailJSON = "{}"
	}
	createdAt := entry.CreatedAt
	if createdAt == "" {
		createdAt = db.NowText()
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO identity_audit_logs
			(action, from_uid, to_uid, provider, identifier, student_id, detail_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		entry.Action, entry.FromUID, entry.ToUID, entry.Provider, entry.Identifier,
		entry.StudentID, entry.DetailJSON, createdAt,
	)
	if err != nil {
		return fmt.Errorf("写入身份审计失败: %w", err)
	}
	return nil
}

// IdentityAuditsByStudent 按学号读取身份变更审计，供测试与排查使用。
func (s *Store) IdentityAuditsByStudent(ctx context.Context, studentID string, limit int) ([]IdentityAudit, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, action, from_uid, to_uid, provider, identifier, student_id, detail_json, created_at
		 FROM identity_audit_logs WHERE student_id = ? ORDER BY id DESC LIMIT ?`,
		studentID, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("查询身份审计失败: %w", err)
	}
	defer rows.Close()

	entries := make([]IdentityAudit, 0, limit)
	for rows.Next() {
		var entry IdentityAudit
		if err := rows.Scan(&entry.ID, &entry.Action, &entry.FromUID, &entry.ToUID, &entry.Provider,
			&entry.Identifier, &entry.StudentID, &entry.DetailJSON, &entry.CreatedAt); err != nil {
			return nil, fmt.Errorf("读取身份审计失败: %w", err)
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历身份审计失败: %w", err)
	}
	return entries, nil
}
