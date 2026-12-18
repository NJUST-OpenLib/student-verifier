package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/njust-store/student-verifier/internal/db"
)

// Profile 是学生在本地库中的档案。
// 同一 uid 可拥有多条档案（升学换学号），同一时刻只有一条 is_primary=1。
type Profile struct {
	StudentID     string
	SchoolAccount string
	Email         string
	CasdoorUser   string
	EmailVerified bool
	FirstLoginAt  string
	LastLoginAt   string
	LoginCount    int
	UID           string
	IsPrimary     bool
	Stage         string
	Status        string
	VerifiedAt    string
}

const profileColumns = `student_id, cas_account, email, casdoor_user, email_verified,
	first_login_at, last_login_at, login_count,
	uid, is_primary, stage, status, verified_at`

func scanProfile(scanner interface{ Scan(...any) error }) (*Profile, error) {
	var profile Profile
	var verified, primary int
	if err := scanner.Scan(
		&profile.StudentID, &profile.SchoolAccount, &profile.Email, &profile.CasdoorUser,
		&verified, &profile.FirstLoginAt, &profile.LastLoginAt, &profile.LoginCount,
		&profile.UID, &primary, &profile.Stage, &profile.Status, &profile.VerifiedAt,
	); err != nil {
		return nil, err
	}
	profile.EmailVerified = verified == 1
	profile.IsPrimary = primary == 1
	return &profile, nil
}

// ConsumeTicket 记录票据核销，主键冲突代表重放。
// 同一张票据只允许成功写入一次，这是防重放的数据库层保证。
func (s *Store) ConsumeTicket(ctx context.Context, ticketHash, studentID, service, clientIP string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO campus_tickets (ticket_hash, student_id, service, client_ip, consumed_at)
		 VALUES (?, ?, ?, ?, ?)`,
		ticketHash, studentID, service, clientIP, db.NowText(),
	)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrTicketReused
		}
		return fmt.Errorf("记录票据失败: %w", err)
	}
	return nil
}

// PurgeTickets 清理早于 before 的票据记录。
func (s *Store) PurgeTickets(ctx context.Context, before string) (int64, error) {
	result, err := s.db.ExecContext(ctx, `DELETE FROM campus_tickets WHERE consumed_at < ?`, before)
	if err != nil {
		return 0, fmt.Errorf("清理票据失败: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("读取清理结果失败: %w", err)
	}
	return affected, nil
}

// UpsertProfile 写入或更新学生档案，返回最新档案与是否首次建档。
// 该函数不管理 uid：新建时 uid 为空串，由上层绑定流程随后回填；
// 已存在的 uid 与绑定关系不会被覆盖。
func (s *Store) UpsertProfile(ctx context.Context, studentID, casAccount, email, casdoorUser string) (*Profile, bool, error) {
	_, err := s.GetProfile(ctx, studentID)
	created := false
	if err != nil {
		if !errors.Is(err, ErrProfileNotFound) {
			return nil, false, err
		}
		created = true
	}

	now := db.NowText()
	if created {
		_, err = s.db.ExecContext(ctx,
			`INSERT INTO student_profiles
				(student_id, cas_account, email, casdoor_user, email_verified, first_login_at, last_login_at, login_count)
			 VALUES (?, ?, ?, ?, 0, ?, ?, 1)`,
			studentID, casAccount, email, casdoorUser, now, now,
		)
	} else {
		// 已绑定账号中心账号的档案保留原绑定，避免校园直登覆盖微信或 QQ 的绑定结果。
		_, err = s.db.ExecContext(ctx,
			`UPDATE student_profiles
			 SET cas_account = ?, email = ?, last_login_at = ?, login_count = login_count + 1,
			     casdoor_user = CASE WHEN casdoor_user = '' THEN ? ELSE casdoor_user END
			 WHERE student_id = ?`,
			casAccount, email, now, casdoorUser, studentID,
		)
	}
	if err != nil {
		return nil, false, fmt.Errorf("写入学生档案失败: %w", err)
	}

	profile, err := s.GetProfile(ctx, studentID)
	if err != nil {
		return nil, created, err
	}
	return profile, created, nil
}

// GetProfile 按学号读取档案。
func (s *Store) GetProfile(ctx context.Context, studentID string) (*Profile, error) {
	profile, err := scanProfile(s.db.QueryRowContext(ctx,
		`SELECT `+profileColumns+` FROM student_profiles WHERE student_id = ?`, studentID))
	if err != nil {
		if isNoRows(err) {
			return nil, ErrProfileNotFound
		}
		return nil, fmt.Errorf("读取学生档案失败: %w", err)
	}
	return profile, nil
}

// GetPrimaryProfileByUID 读取账号当前生效的学籍档案。
func (s *Store) GetPrimaryProfileByUID(ctx context.Context, uid string) (*Profile, error) {
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return nil, ErrProfileNotFound
	}
	profile, err := scanProfile(s.db.QueryRowContext(ctx,
		`SELECT `+profileColumns+` FROM student_profiles WHERE uid = ? AND is_primary = 1 LIMIT 1`, uid))
	if err != nil {
		if isNoRows(err) {
			return nil, ErrProfileNotFound
		}
		return nil, fmt.Errorf("读取主学籍档案失败: %w", err)
	}
	return profile, nil
}

// ListProfilesByUID 返回账号名下的全部学籍档案，主档案在前。
func (s *Store) ListProfilesByUID(ctx context.Context, uid string) ([]Profile, error) {
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return []Profile{}, nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+profileColumns+` FROM student_profiles WHERE uid = ? ORDER BY is_primary DESC, student_id ASC`,
		uid,
	)
	if err != nil {
		return nil, fmt.Errorf("查询账号学籍档案失败: %w", err)
	}
	defer rows.Close()

	profiles := make([]Profile, 0, 2)
	for rows.Next() {
		profile, scanErr := scanProfile(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("读取账号学籍档案失败: %w", scanErr)
		}
		profiles = append(profiles, *profile)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历账号学籍档案失败: %w", err)
	}
	return profiles, nil
}

// ProfileBinding 描述一次学号与账号 uid 的绑定写入。
type ProfileBinding struct {
	StudentID     string
	UID           string
	CasdoorUser   string
	SchoolAccount string
	Email         string
	EmailVerified bool
	Stage         string
	VerifiedAt    string
}

// BindProfile 把学号绑定到指定 uid 并建立或更新主档案。
// 学号已被其他 uid 占用时返回 ErrStudentIDBound；
// 该 uid 已有其他主学号时返回 ErrAccountHasPrimary，普通绑定不允许覆盖。
func (s *Store) BindProfile(ctx context.Context, in ProfileBinding) (*Profile, bool, error) {
	studentID := strings.TrimSpace(in.StudentID)
	uid := strings.TrimSpace(in.UID)
	casdoorUser := strings.TrimSpace(in.CasdoorUser)
	if studentID == "" || uid == "" {
		return nil, false, errors.New("学号与账号 uid 均不能为空")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, fmt.Errorf("开启事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var existingUID string
	var existingCasdoor string
	found := true
	switch err := tx.QueryRowContext(ctx,
		`SELECT uid, casdoor_user FROM student_profiles WHERE student_id = ?`, studentID,
	).Scan(&existingUID, &existingCasdoor); {
	case err == nil:
	case isNoRows(err):
		found = false
	default:
		return nil, false, fmt.Errorf("检查学号档案失败: %w", err)
	}

	if found && existingUID != "" && existingUID != uid {
		return nil, false, ErrStudentIDBound
	}

	var otherPrimary int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM student_profiles
		 WHERE uid = ? AND is_primary = 1 AND student_id <> ?`, uid, studentID,
	).Scan(&otherPrimary); err != nil {
		return nil, false, fmt.Errorf("检查账号已有学籍失败: %w", err)
	}
	if otherPrimary > 0 {
		return nil, false, ErrAccountHasPrimary
	}

	if casdoorUser == "" && found {
		casdoorUser = existingCasdoor
	}

	now := db.NowText()
	verifiedAt := strings.TrimSpace(in.VerifiedAt)
	if verifiedAt == "" {
		verifiedAt = now
	}
	stage := strings.TrimSpace(in.Stage)
	if stage == "" {
		stage = "undergraduate"
	}
	verified := 0
	if in.EmailVerified {
		verified = 1
	}

	created := !found
	if created {
		_, err = tx.ExecContext(ctx,
			`INSERT INTO student_profiles
				(student_id, cas_account, email, casdoor_user, email_verified,
				 first_login_at, last_login_at, login_count,
				 uid, is_primary, stage, status, verified_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, 1, ?, 'active', ?)`,
			studentID, in.SchoolAccount, in.Email, casdoorUser, verified, now, now,
			uid, stage, verifiedAt,
		)
	} else {
		_, err = tx.ExecContext(ctx,
			`UPDATE student_profiles
			 SET uid = ?, casdoor_user = CASE WHEN ? = '' THEN casdoor_user ELSE ? END,
			     cas_account = CASE WHEN ? = '' THEN cas_account ELSE ? END,
			     email = CASE WHEN ? = '' THEN email ELSE ? END,
			     email_verified = CASE WHEN ? = 1 THEN 1 ELSE email_verified END,
			     is_primary = 1, status = 'active',
			     verified_at = CASE WHEN verified_at = '' THEN ? ELSE verified_at END,
			     last_login_at = ?, login_count = login_count + 1
			 WHERE student_id = ?`,
			uid, casdoorUser, casdoorUser,
			in.SchoolAccount, in.SchoolAccount,
			in.Email, in.Email,
			verified, verifiedAt, now, studentID,
		)
	}
	if err != nil {
		if isUniqueViolation(err) {
			return nil, false, ErrStudentIDBound
		}
		return nil, false, fmt.Errorf("写入账号绑定失败: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, false, fmt.Errorf("提交账号绑定失败: %w", err)
	}

	profile, err := s.GetProfile(ctx, studentID)
	if err != nil {
		return nil, created, err
	}
	return profile, created, nil
}

// UpgradePrimaryProfile 给已激活账号新增一个主学号，原主档案转为历史（graduated）。
// 新学号已被其他账号占用时返回 ErrStudentIDBound。
func (s *Store) UpgradePrimaryProfile(ctx context.Context, uid, newStudentID, email, stage, casdoorUser string) (*Profile, *Profile, error) {
	uid = strings.TrimSpace(uid)
	newStudentID = strings.TrimSpace(newStudentID)
	if uid == "" || newStudentID == "" {
		return nil, nil, errors.New("uid 与新学号均不能为空")
	}
	if strings.TrimSpace(stage) == "" {
		stage = "undergraduate"
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("开启事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	oldProfile, err := scanProfile(tx.QueryRowContext(ctx,
		`SELECT `+profileColumns+` FROM student_profiles WHERE uid = ? AND is_primary = 1 LIMIT 1`, uid))
	if err != nil {
		if isNoRows(err) {
			return nil, nil, ErrProfileNotFound
		}
		return nil, nil, fmt.Errorf("读取原主学籍失败: %w", err)
	}
	if oldProfile.StudentID == newStudentID {
		return oldProfile, oldProfile, nil
	}

	var occupied int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM student_profiles WHERE student_id = ?`, newStudentID,
	).Scan(&occupied); err != nil {
		return nil, nil, fmt.Errorf("检查新学号占用失败: %w", err)
	}
	if occupied > 0 {
		return nil, nil, ErrStudentIDBound
	}

	var ownerCasdoor string
	if err := tx.QueryRowContext(ctx, `SELECT casdoor_user FROM users WHERE uid = ?`, uid).Scan(&ownerCasdoor); err != nil && !isNoRows(err) {
		return nil, nil, fmt.Errorf("读取账号名失败: %w", err)
	}
	if strings.TrimSpace(casdoorUser) == "" {
		casdoorUser = ownerCasdoor
	}
	if casdoorUser == "" {
		casdoorUser = oldProfile.CasdoorUser
	}

	now := db.NowText()
	if _, err := tx.ExecContext(ctx,
		`UPDATE student_profiles SET is_primary = 0, status = 'graduated' WHERE student_id = ?`,
		oldProfile.StudentID,
	); err != nil {
		return nil, nil, fmt.Errorf("归档原学籍失败: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO student_profiles
			(student_id, cas_account, email, casdoor_user, email_verified,
			 first_login_at, last_login_at, login_count,
			 uid, is_primary, stage, status, verified_at)
		 VALUES (?, ?, ?, ?, 0, ?, ?, 1, ?, 1, ?, 'active', ?)`,
		newStudentID, oldProfile.SchoolAccount, email, casdoorUser, now, now, uid, stage, now,
	); err != nil {
		if isUniqueViolation(err) {
			return nil, nil, ErrStudentIDBound
		}
		return nil, nil, fmt.Errorf("写入新学籍档案失败: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, fmt.Errorf("提交学籍升级失败: %w", err)
	}

	newProfile, err := s.GetProfile(ctx, newStudentID)
	if err != nil {
		return nil, nil, err
	}
	updatedOld, err := s.GetProfile(ctx, oldProfile.StudentID)
	if err != nil {
		return newProfile, oldProfile, nil
	}
	return newProfile, updatedOld, nil
}

// FindProfileByCasdoorUser 按账号中心账号名查找其主学籍档案。
// 该账号尚未绑定学号时返回 ErrProfileNotFound。
func (s *Store) FindProfileByCasdoorUser(ctx context.Context, casdoorUser string) (*Profile, error) {
	casdoorUser = strings.TrimSpace(casdoorUser)
	if casdoorUser == "" {
		return nil, ErrProfileNotFound
	}

	var studentID string
	err := s.db.QueryRowContext(ctx,
		`SELECT p.student_id FROM users u
		 JOIN student_profiles p ON p.uid = u.uid AND p.is_primary = 1
		 WHERE u.casdoor_user = ? LIMIT 1`, casdoorUser,
	).Scan(&studentID)
	if err != nil && !isNoRows(err) {
		return nil, fmt.Errorf("查询账号绑定失败: %w", err)
	}
	if isNoRows(err) {
		// 兼容尚未回填 uid 的存量档案。
		err = s.db.QueryRowContext(ctx,
			`SELECT student_id FROM student_profiles
			 WHERE casdoor_user = ? AND is_primary = 1 LIMIT 1`, casdoorUser,
		).Scan(&studentID)
		if err != nil {
			if isNoRows(err) {
				return nil, ErrProfileNotFound
			}
			return nil, fmt.Errorf("查询账号绑定失败: %w", err)
		}
	}
	return s.GetProfile(ctx, studentID)
}

// RecordProfileLogin 更新档案的最近登录时间与次数。
func (s *Store) RecordProfileLogin(ctx context.Context, studentID string) error {
	result, err := s.db.ExecContext(ctx,
		`UPDATE student_profiles SET last_login_at = ?, login_count = login_count + 1 WHERE student_id = ?`,
		db.NowText(), studentID,
	)
	if err != nil {
		return fmt.Errorf("更新登录时间失败: %w", err)
	}
	if affected, err := result.RowsAffected(); err == nil && affected == 0 {
		return ErrProfileNotFound
	}
	return nil
}

// MarkEmailVerified 标记档案中的教育邮箱已通过验证。
func (s *Store) MarkEmailVerified(ctx context.Context, studentID, email string) error {
	result, err := s.db.ExecContext(ctx,
		`UPDATE student_profiles SET email = ?, email_verified = 1 WHERE student_id = ?`,
		email, studentID,
	)
	if err != nil {
		return fmt.Errorf("更新邮箱验证状态失败: %w", err)
	}
	if affected, err := result.RowsAffected(); err == nil && affected == 0 {
		return ErrProfileNotFound
	}
	return nil
}

// SetProfileUID 回填存量档案的 uid。
func (s *Store) SetProfileUID(ctx context.Context, studentID, uid string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE student_profiles SET uid = ? WHERE student_id = ? AND uid = ''`,
		strings.TrimSpace(uid), studentID,
	)
	if err != nil {
		return fmt.Errorf("回填档案 uid 失败: %w", err)
	}
	return nil
}

// ListProfilesWithoutUID 返回尚未回填 uid 的存量档案。
func (s *Store) ListProfilesWithoutUID(ctx context.Context) ([]Profile, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+profileColumns+` FROM student_profiles WHERE uid = '' ORDER BY student_id`)
	if err != nil {
		return nil, fmt.Errorf("查询未回填档案失败: %w", err)
	}
	defer rows.Close()

	profiles := make([]Profile, 0, 8)
	for rows.Next() {
		profile, scanErr := scanProfile(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("读取未回填档案失败: %w", scanErr)
		}
		profiles = append(profiles, *profile)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历未回填档案失败: %w", err)
	}
	return profiles, nil
}

// CountStudents 返回已建档学生数量。
func (s *Store) CountStudents(ctx context.Context) (int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM student_profiles`).Scan(&count); err != nil {
		return 0, fmt.Errorf("统计学生数量失败: %w", err)
	}
	return count, nil
}

// CountUsersByStatus 统计指定状态的账号数量，供验收测试断言不产生双账号。
func (s *Store) CountUsersByStatus(ctx context.Context, status string) (int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE status = ?`, status).Scan(&count); err != nil {
		return 0, fmt.Errorf("统计账号数量失败: %w", err)
	}
	return count, nil
}
