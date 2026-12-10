package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/njust-store/student-verifier/internal/db"
)

// AuditEntry 是审计日志条目。
type AuditEntry struct {
	ID        int64  `json:"id"`
	Event     string `json:"event"`
	StudentID string `json:"studentId"`
	ClientIP  string `json:"clientIp"`
	Detail    string `json:"detail"`
	CreatedAt string `json:"createdAt"`
}

// AppendAudit 写入一条审计日志。detail 不允许包含密钥、密码与验证码明文。
func (s *Store) AppendAudit(ctx context.Context, event, studentID, clientIP, detail string) error {
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO audit_logs (event, student_id, client_ip, detail, created_at) VALUES (?, ?, ?, ?, ?)`,
		event, studentID, clientIP, detail, db.NowText(),
	); err != nil {
		return fmt.Errorf("写入审计日志失败: %w", err)
	}
	return nil
}

// RecentAudit 返回最近的审计日志。
func (s *Store) RecentAudit(ctx context.Context, limit int) ([]AuditEntry, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, event, student_id, client_ip, detail, created_at
		 FROM audit_logs ORDER BY id DESC LIMIT ?`, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("查询审计日志失败: %w", err)
	}
	defer rows.Close()

	entries := make([]AuditEntry, 0, limit)
	for rows.Next() {
		var entry AuditEntry
		if err := rows.Scan(&entry.ID, &entry.Event, &entry.StudentID, &entry.ClientIP, &entry.Detail, &entry.CreatedAt); err != nil {
			return nil, fmt.Errorf("读取审计日志失败: %w", err)
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历审计日志失败: %w", err)
	}
	return entries, nil
}

// CountAuditSince 统计自 since 起的审计事件数量。
func (s *Store) CountAuditSince(ctx context.Context, since string) (int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM audit_logs WHERE created_at >= ?`, since).Scan(&count); err != nil {
		return 0, fmt.Errorf("统计审计事件失败: %w", err)
	}
	return count, nil
}

// loginEvents 是代表一次登录成功的事件名，用于学生自查登录记录。
var loginEvents = []string{"campus_login", "cas_ticket_bound", "oauth_login", "oauth_login_pending"}

// LoginHistoryByStudent 返回指定学号最近的登录类事件，按时间倒序。
func (s *Store) LoginHistoryByStudent(ctx context.Context, studentID string, limit int) ([]AuditEntry, error) {
	if studentID == "" {
		return []AuditEntry{}, nil
	}
	if limit <= 0 || limit > 50 {
		limit = 10
	}

	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(loginEvents)), ",")
	args := make([]any, 0, len(loginEvents)+2)
	args = append(args, studentID)
	for _, event := range loginEvents {
		args = append(args, event)
	}
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx,
		`SELECT id, event, student_id, client_ip, detail, created_at
		 FROM audit_logs
		 WHERE student_id = ? AND event IN (`+placeholders+`)
		 ORDER BY id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("查询登录记录失败: %w", err)
	}
	defer rows.Close()

	entries := make([]AuditEntry, 0, limit)
	for rows.Next() {
		var entry AuditEntry
		if err := rows.Scan(&entry.ID, &entry.Event, &entry.StudentID, &entry.ClientIP, &entry.Detail, &entry.CreatedAt); err != nil {
			return nil, fmt.Errorf("读取登录记录失败: %w", err)
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历登录记录失败: %w", err)
	}
	return entries, nil
}
