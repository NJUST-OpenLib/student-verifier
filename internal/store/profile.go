package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/njust-store/student-verifier/internal/db"
)

// Profile 是学生在本地库中的档案。
type Profile struct {
	StudentID     string
	SchoolAccount string
	Email         string
	CasdoorUser   string
	EmailVerified bool
	FirstLoginAt  string
	LastLoginAt   string
	LoginCount    int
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
func (s *Store) UpsertProfile(ctx context.Context, studentID, casAccount, email, casdoorUser string) (*Profile, bool, error) {
	_, err := s.GetProfile(ctx, studentID)
	created := false
	if err != nil {
		if err != ErrProfileNotFound {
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
		if isUniqueViolation(err) {
			return nil, false, ErrCasdoorUserBound
		}
		return nil, false, fmt.Errorf("写入学生档案失败: %w", err)
	}

	profile, err := s.GetProfile(ctx, studentID)
	if err != nil {
		return nil, false, err
	}
	return profile, created, nil
}

// GetProfile 按学号读取档案。
func (s *Store) GetProfile(ctx context.Context, studentID string) (*Profile, error) {
	var profile Profile
	var verified int
	err := s.db.QueryRowContext(ctx,
		`SELECT student_id, cas_account, email, casdoor_user, email_verified, first_login_at, last_login_at, login_count
		 FROM student_profiles WHERE student_id = ?`, studentID,
	).Scan(
		&profile.StudentID, &profile.SchoolAccount, &profile.Email, &profile.CasdoorUser,
		&verified, &profile.FirstLoginAt, &profile.LastLoginAt, &profile.LoginCount,
	)
	if err != nil {
		if isNoRows(err) {
			return nil, ErrProfileNotFound
		}
		return nil, fmt.Errorf("读取学生档案失败: %w", err)
	}
	profile.EmailVerified = verified == 1
	return &profile, nil
}

// BindingInput 描述一次账号中心账号与学号的绑定请求。
type BindingInput struct {
	StudentID     string
	CasdoorUser   string
	SchoolAccount string
	Email         string
	EmailVerified bool
}

// FindProfileByCasdoorUser 按账号中心账号名查找档案。
// 该账号尚未绑定学号时返回 ErrProfileNotFound。
func (s *Store) FindProfileByCasdoorUser(ctx context.Context, casdoorUser string) (*Profile, error) {
	if strings.TrimSpace(casdoorUser) == "" {
		return nil, ErrProfileNotFound
	}

	var studentID string
	err := s.db.QueryRowContext(ctx,
		`SELECT student_id FROM student_profiles WHERE casdoor_user = ?`, casdoorUser,
	).Scan(&studentID)
	if err != nil {
		if isNoRows(err) {
			return nil, ErrProfileNotFound
		}
		return nil, fmt.Errorf("查询账号绑定失败: %w", err)
	}
	return s.GetProfile(ctx, studentID)
}

// BindStudentIdentity 把账号中心账号绑定到指定学号，档案不存在时创建。
// 账号已被其他学号占用时返回 ErrCasdoorUserBound，该判断同时由唯一索引兜底。
func (s *Store) BindStudentIdentity(ctx context.Context, in BindingInput) (*Profile, bool, error) {
	studentID := strings.TrimSpace(in.StudentID)
	casdoorUser := strings.TrimSpace(in.CasdoorUser)
	if studentID == "" || casdoorUser == "" {
		return nil, false, errors.New("学号与账号中心账号均不能为空")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, fmt.Errorf("开启事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var owner string
	switch err := tx.QueryRowContext(ctx,
		`SELECT student_id FROM student_profiles WHERE casdoor_user = ? AND student_id <> ?`,
		casdoorUser, studentID,
	).Scan(&owner); {
	case err == nil:
		return nil, false, ErrCasdoorUserBound
	case !isNoRows(err):
		return nil, false, fmt.Errorf("检查账号占用失败: %w", err)
	}

	var existing int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM student_profiles WHERE student_id = ?`, studentID,
	).Scan(&existing); err != nil {
		return nil, false, fmt.Errorf("检查学号档案失败: %w", err)
	}
	created := existing == 0

	verified := 0
	if in.EmailVerified {
		verified = 1
	}
	now := db.NowText()

	if created {
		_, err = tx.ExecContext(ctx,
			`INSERT INTO student_profiles
				(student_id, cas_account, email, casdoor_user, email_verified, first_login_at, last_login_at, login_count)
			 VALUES (?, ?, ?, ?, ?, ?, ?, 1)`,
			studentID, in.SchoolAccount, in.Email, casdoorUser, verified, now, now,
		)
	} else {
		_, err = tx.ExecContext(ctx,
			`UPDATE student_profiles
			 SET casdoor_user = ?, last_login_at = ?, login_count = login_count + 1,
			     cas_account = CASE WHEN ? = '' THEN cas_account ELSE ? END,
			     email = CASE WHEN ? = '' THEN email ELSE ? END,
			     email_verified = CASE WHEN ? = 1 THEN 1 ELSE email_verified END
			 WHERE student_id = ?`,
			casdoorUser, now, in.SchoolAccount, in.SchoolAccount, in.Email, in.Email, verified, studentID,
		)
	}
	if err != nil {
		if isUniqueViolation(err) {
			return nil, false, ErrCasdoorUserBound
		}
		return nil, false, fmt.Errorf("写入账号绑定失败: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, false, fmt.Errorf("提交账号绑定失败: %w", err)
	}

	profile, err := s.GetProfile(ctx, studentID)
	if err != nil {
		return nil, false, err
	}
	return profile, created, nil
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

// CountStudents 返回已建档学生数量。
func (s *Store) CountStudents(ctx context.Context) (int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM student_profiles`).Scan(&count); err != nil {
		return 0, fmt.Errorf("统计学生数量失败: %w", err)
	}
	return count, nil
}
