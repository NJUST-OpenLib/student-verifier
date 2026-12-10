package store

import (
	"context"
	"fmt"
	"time"

	"github.com/njust-store/student-verifier/internal/db"
)

// EmailCode 表示一条邮箱验证码记录，库内只保存摘要。
type EmailCode struct {
	ID        int64
	StudentID string
	Email     string
	Purpose   string
	CodeHash  string
	Attempts  int
	ExpiresAt string
	CreatedAt string
	Consumed  bool
}

// CreateEmailCode 写入验证码记录。
func (s *Store) CreateEmailCode(ctx context.Context, studentID, email, purpose, codeHash string, expiresAt time.Time) (int64, error) {
	result, err := s.db.ExecContext(ctx,
		`INSERT INTO email_verifications
			(student_id, email, purpose, code_hash, attempts, expires_at, created_at)
		 VALUES (?, ?, ?, ?, 0, ?, ?)`,
		studentID, email, purpose, codeHash, expiresAt.UTC().Format(time.RFC3339), db.NowText(),
	)
	if err != nil {
		return 0, fmt.Errorf("写入验证码失败: %w", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("读取验证码编号失败: %w", err)
	}
	return id, nil
}

// LatestEmailCode 返回指定用户与用途下最新的一条验证码记录。
func (s *Store) LatestEmailCode(ctx context.Context, studentID, purpose string) (*EmailCode, error) {
	var record EmailCode
	var consumedAt *string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, student_id, email, purpose, code_hash, attempts, expires_at, created_at, consumed_at
		 FROM email_verifications
		 WHERE student_id = ? AND purpose = ?
		 ORDER BY created_at DESC, id DESC
		 LIMIT 1`,
		studentID, purpose,
	).Scan(
		&record.ID, &record.StudentID, &record.Email, &record.Purpose,
		&record.CodeHash, &record.Attempts, &record.ExpiresAt, &record.CreatedAt, &consumedAt,
	)
	if err != nil {
		if isNoRows(err) {
			return nil, ErrCodeNotFound
		}
		return nil, fmt.Errorf("读取验证码失败: %w", err)
	}
	record.Consumed = consumedAt != nil && *consumedAt != ""
	return &record, nil
}

// IncrementAttempts 累加校验次数并返回累加后的值。
func (s *Store) IncrementAttempts(ctx context.Context, id int64) (int, error) {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE email_verifications SET attempts = attempts + 1 WHERE id = ?`, id); err != nil {
		return 0, fmt.Errorf("更新校验次数失败: %w", err)
	}
	var attempts int
	if err := s.db.QueryRowContext(ctx,
		`SELECT attempts FROM email_verifications WHERE id = ?`, id).Scan(&attempts); err != nil {
		return 0, fmt.Errorf("读取校验次数失败: %w", err)
	}
	return attempts, nil
}

// ConsumeCode 将验证码置为已使用，重复消费返回 ErrCodeConsumed。
func (s *Store) ConsumeCode(ctx context.Context, id int64) error {
	result, err := s.db.ExecContext(ctx,
		`UPDATE email_verifications SET consumed_at = ? WHERE id = ? AND consumed_at IS NULL`,
		db.NowText(), id,
	)
	if err != nil {
		return fmt.Errorf("标记验证码失败: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("读取标记结果失败: %w", err)
	}
	if affected == 0 {
		return ErrCodeConsumed
	}
	return nil
}

// LastCodeCreatedAt 返回指定用户最近一次发码时间，用于冷却判断。
func (s *Store) LastCodeCreatedAt(ctx context.Context, studentID, purpose string) (time.Time, bool, error) {
	var raw string
	err := s.db.QueryRowContext(ctx,
		`SELECT created_at FROM email_verifications
		 WHERE student_id = ? AND purpose = ?
		 ORDER BY created_at DESC, id DESC LIMIT 1`,
		studentID, purpose,
	).Scan(&raw)
	if err != nil {
		if isNoRows(err) {
			return time.Time{}, false, nil
		}
		return time.Time{}, false, fmt.Errorf("读取发码时间失败: %w", err)
	}
	createdAt, err := db.ParseText(raw)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("解析发码时间失败: %w", err)
	}
	return createdAt, true, nil
}

// PurgeEmailCodes 清理早于 before 的验证码记录。
func (s *Store) PurgeEmailCodes(ctx context.Context, before string) (int64, error) {
	result, err := s.db.ExecContext(ctx, `DELETE FROM email_verifications WHERE created_at < ?`, before)
	if err != nil {
		return 0, fmt.Errorf("清理验证码失败: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("读取清理结果失败: %w", err)
	}
	return affected, nil
}
