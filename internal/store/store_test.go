package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/njust-store/student-verifier/internal/db"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	ctx := context.Background()

	workDir, err := os.MkdirTemp("", "student-verifier-store-")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	handle, err := db.Open(ctx, filepath.Join(workDir, "test.db"))
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	t.Cleanup(func() {
		handle.Close()
		removeTempDir(workDir)
	})
	if err := db.Migrate(ctx, handle); err != nil {
		t.Fatalf("迁移测试数据库失败: %v", err)
	}
	return New(handle)
}

func TestConsumeTicketPreventsReplay(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)

	if err := dataStore.ConsumeTicket(ctx, "hash-1", "2026000001", "https://bkjw.njust.edu.cn/index", "127.0.0.1"); err != nil {
		t.Fatalf("首次核销应当成功: %v", err)
	}

	err := dataStore.ConsumeTicket(ctx, "hash-1", "2026000001", "https://bkjw.njust.edu.cn/index", "127.0.0.1")
	if !errors.Is(err, ErrTicketReused) {
		t.Fatalf("重复核销应当返回 ErrTicketReused，实际: %v", err)
	}

	if err := dataStore.ConsumeTicket(ctx, "hash-2", "2026000001", "https://bkjw.njust.edu.cn/index", "127.0.0.1"); err != nil {
		t.Fatalf("不同票据应当允许: %v", err)
	}
}

func TestPurgeTickets(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)

	if err := dataStore.ConsumeTicket(ctx, "hash-old", "2026000001", "https://bkjw.njust.edu.cn/index", "127.0.0.1"); err != nil {
		t.Fatalf("写入票据失败: %v", err)
	}
	future := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	removed, err := dataStore.PurgeTickets(ctx, future)
	if err != nil {
		t.Fatalf("清理票据失败: %v", err)
	}
	if removed != 1 {
		t.Fatalf("清理数量错误: %d", removed)
	}
}

func TestUpsertProfile(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)

	profile, created, err := dataStore.UpsertProfile(ctx, "2026000001", "2026000001", "2026000001@njust.edu.cn", "2026000001")
	if err != nil {
		t.Fatalf("首次建档失败: %v", err)
	}
	if !created {
		t.Fatal("首次建档应返回 created=true")
	}
	if profile.LoginCount != 1 || profile.EmailVerified {
		t.Fatalf("初始档案状态错误: %+v", profile)
	}

	again, created, err := dataStore.UpsertProfile(ctx, "2026000001", "2026000001", "2026000001@njust.edu.cn", "2026000001")
	if err != nil {
		t.Fatalf("二次登录失败: %v", err)
	}
	if created {
		t.Fatal("二次登录不应返回 created=true")
	}
	if again.LoginCount != 2 {
		t.Fatalf("登录次数未累加: %d", again.LoginCount)
	}

	if err := dataStore.MarkEmailVerified(ctx, "2026000001", "2026000001@njust.edu.cn"); err != nil {
		t.Fatalf("标记邮箱验证失败: %v", err)
	}
	verified, err := dataStore.GetProfile(ctx, "2026000001")
	if err != nil {
		t.Fatalf("读取档案失败: %v", err)
	}
	if !verified.EmailVerified {
		t.Fatal("邮箱验证状态未更新")
	}

	if _, err := dataStore.GetProfile(ctx, "missing"); !errors.Is(err, ErrProfileNotFound) {
		t.Fatalf("不存在的档案应返回 ErrProfileNotFound，实际: %v", err)
	}
}

func TestEmailCodeLifecycle(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)

	expiresAt := time.Now().Add(10 * time.Minute)
	id, err := dataStore.CreateEmailCode(ctx, "2026000001", "2026000001@njust.edu.cn", "email_verify", "hash-value", expiresAt)
	if err != nil {
		t.Fatalf("写入验证码失败: %v", err)
	}

	record, err := dataStore.LatestEmailCode(ctx, "2026000001", "email_verify")
	if err != nil {
		t.Fatalf("读取验证码失败: %v", err)
	}
	if record.ID != id || record.CodeHash != "hash-value" || record.Consumed {
		t.Fatalf("验证码记录内容错误: %+v", record)
	}

	attempts, err := dataStore.IncrementAttempts(ctx, id)
	if err != nil {
		t.Fatalf("累加次数失败: %v", err)
	}
	if attempts != 1 {
		t.Fatalf("次数累加错误: %d", attempts)
	}

	if err := dataStore.ConsumeCode(ctx, id); err != nil {
		t.Fatalf("消费验证码失败: %v", err)
	}
	if err := dataStore.ConsumeCode(ctx, id); !errors.Is(err, ErrCodeConsumed) {
		t.Fatalf("重复消费应返回 ErrCodeConsumed，实际: %v", err)
	}

	createdAt, exists, err := dataStore.LastCodeCreatedAt(ctx, "2026000001", "email_verify")
	if err != nil {
		t.Fatalf("读取消费时间失败: %v", err)
	}
	if !exists || createdAt.IsZero() {
		t.Fatal("应当存在发码记录")
	}

	if _, _, err := dataStore.LastCodeCreatedAt(ctx, "2026000002", "email_verify"); err != nil {
		t.Fatalf("无记录时不应报错: %v", err)
	}
}

func TestAuditLog(t *testing.T) {
	ctx := context.Background()
	dataStore := newTestStore(t)

	if err := dataStore.AppendAudit(ctx, "campus_login", "2026000001", "127.0.0.1", "new_user=true"); err != nil {
		t.Fatalf("写审计日志失败: %v", err)
	}
	entries, err := dataStore.RecentAudit(ctx, 10)
	if err != nil {
		t.Fatalf("读审计日志失败: %v", err)
	}
	if len(entries) != 1 || entries[0].Event != "campus_login" {
		t.Fatalf("审计日志内容错误: %+v", entries)
	}

	count, err := dataStore.CountAuditSince(ctx, time.Now().UTC().Add(-time.Hour).Format(time.RFC3339))
	if err != nil {
		t.Fatalf("统计审计日志失败: %v", err)
	}
	if count != 1 {
		t.Fatalf("审计计数错误: %d", count)
	}
}

// removeTempDir 在 Windows 上重试删除临时目录，
// SQLite 关闭连接后文件句柄可能延迟释放，直接删除会报目录非空。
func removeTempDir(dir string) {
	for attempt := 0; attempt < 20; attempt++ {
		if err := os.RemoveAll(dir); err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}
