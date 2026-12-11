package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/njust-store/student-verifier/internal/db"
)

// InsertSSOTicket 写入一张一次性票据的哈希。明文票据只能由调用方返回给 App。
func (s *Store) InsertSSOTicket(ctx context.Context, ticketHash, studentID, clientID string, expiresAt time.Time) error {
	ticketHash = strings.TrimSpace(ticketHash)
	studentID = strings.TrimSpace(studentID)
	clientID = strings.TrimSpace(clientID)
	if ticketHash == "" || studentID == "" || clientID == "" {
		return errors.New("票据哈希、学号与 clientId 不能为空")
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sso_tickets (ticket_hash, student_id, client_id, created_at, expires_at)
		 VALUES (?, ?, ?, ?, ?)`,
		ticketHash, studentID, clientID, db.NowText(), expiresAt.UTC().Format(time.RFC3339),
	)
	if err != nil {
		return fmt.Errorf("写入 SSO 票据失败: %w", err)
	}
	return nil
}

// ConsumeSSOTicket 原子消费一张票据并返回学号。
//
// 票据必须存在、属于该 client、未过期且未使用；重复消费返回
// ErrSSOTicketUsed，过期返回 ErrSSOTicketExpired。整个过程在事务内完成，
// 避免两个第三方服务并发拿到同一张票。
func (s *Store) ConsumeSSOTicket(ctx context.Context, ticketHash, clientID string, now time.Time) (string, error) {
	ticketHash = strings.TrimSpace(ticketHash)
	clientID = strings.TrimSpace(clientID)
	if ticketHash == "" || clientID == "" {
		return "", ErrSSOTicketNotFound
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("开启 SSO 票据事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var studentID, expiresRaw string
	var consumed sql.NullString
	err = tx.QueryRowContext(ctx,
		`SELECT student_id, expires_at, consumed_at
		 FROM sso_tickets WHERE ticket_hash = ? AND client_id = ?`,
		ticketHash, clientID,
	).Scan(&studentID, &expiresRaw, &consumed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrSSOTicketNotFound
	}
	if err != nil {
		return "", fmt.Errorf("读取 SSO 票据失败: %w", err)
	}
	if consumed.Valid && strings.TrimSpace(consumed.String) != "" {
		return "", ErrSSOTicketUsed
	}
	expiresAt, err := db.ParseText(expiresRaw)
	if err != nil {
		return "", fmt.Errorf("解析 SSO 票据过期时间失败: %w", err)
	}
	if !now.UTC().Before(expiresAt.UTC()) {
		return "", ErrSSOTicketExpired
	}

	result, err := tx.ExecContext(ctx,
		`UPDATE sso_tickets SET consumed_at = ?
		 WHERE ticket_hash = ? AND client_id = ? AND consumed_at IS NULL`,
		now.UTC().Format(time.RFC3339), ticketHash, clientID,
	)
	if err != nil {
		return "", fmt.Errorf("消费 SSO 票据失败: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return "", fmt.Errorf("读取 SSO 票据消费结果失败: %w", err)
	}
	if affected != 1 {
		return "", ErrSSOTicketUsed
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("提交 SSO 票据消费失败: %w", err)
	}
	return studentID, nil
}

// PurgeSSOTickets 删除超过 before 的已消费/过期票据，避免表无限增长。
func (s *Store) PurgeSSOTickets(ctx context.Context, before time.Time) (int64, error) {
	result, err := s.db.ExecContext(ctx,
		`DELETE FROM sso_tickets WHERE expires_at < ?`, before.UTC().Format(time.RFC3339))
	if err != nil {
		return 0, fmt.Errorf("清理 SSO 票据失败: %w", err)
	}
	return result.RowsAffected()
}
