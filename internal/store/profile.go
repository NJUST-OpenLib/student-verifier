package store

import (
	"context"
	"fmt"

	"github.com/njust-store/student-verifier/internal/db"
)

// Profile 是学生在本地库中的档案。
type Profile struct {
	StudentID     string
	CASAccount    string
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
		_, err = s.db.ExecContext(ctx,
			`UPDATE student_profiles
			 SET cas_account = ?, email = ?, casdoor_user = ?, last_login_at = ?, login_count = login_count + 1
			 WHERE student_id = ?`,
			casAccount, email, casdoorUser, now, studentID,
		)
	}
	if err != nil {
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
		&profile.StudentID, &profile.CASAccount, &profile.Email, &profile.CasdoorUser,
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
