package settings

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njust-store/student-verifier/internal/config"
	"github.com/njust-store/student-verifier/internal/db"
)

func testSeed() config.SettingsSeed {
	return config.SettingsSeed{
		SchoolAuthBaseURL:  "https://ids.njust.edu.cn/authserver",
		AllowedSchoolHosts: []string{"bkjw.njust.edu.cn", "ehall2.njust.edu.cn"},
		EmailSuffix:        "@njust.edu.cn",
		SMTPHost:           "smtp.exmail.qq.com",
		SMTPPort:           465,
		SMTPUsername:       "noreply@njust.store",
		SMTPPassword:       "initial-secret",
		SMTPFrom:           "南理工校园账号中心 <noreply@njust.store>",
	}
}

func newTestService(t *testing.T) *Service {
	t.Helper()
	ctx := context.Background()

	workDir, err := os.MkdirTemp("", "student-verifier-settings-")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	handle, err := db.Open(ctx, filepath.Join(workDir, "settings.db"))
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

	service, err := New(ctx, handle, testSeed(), nil)
	if err != nil {
		t.Fatalf("初始化配置服务失败: %v", err)
	}
	return service
}

func TestDefaultsSeeded(t *testing.T) {
	ctx := context.Background()
	service := newTestService(t)

	if got := service.EmailSuffix(ctx); got != "@njust.edu.cn" {
		t.Fatalf("邮箱后缀默认值错误: %s", got)
	}
	hosts := service.AllowedSchoolHosts(ctx)
	if len(hosts) != 2 || hosts[0] != "bkjw.njust.edu.cn" {
		t.Fatalf("白名单默认值错误: %v", hosts)
	}
	smtpCfg := service.SMTP(ctx)
	if smtpCfg.Port != 465 || smtpCfg.Password != "initial-secret" || smtpCfg.Mock {
		t.Fatalf("SMTP 默认值错误: %+v", smtpCfg)
	}
	if service.SessionTTL(ctx).Hours() != 12 {
		t.Fatalf("会话有效期默认值错误: %v", service.SessionTTL(ctx))
	}
}

func TestHotUpdateTakesEffectImmediately(t *testing.T) {
	ctx := context.Background()
	service := newTestService(t)

	if err := service.Set(ctx, KeyEmailSuffix, "@smail.njust.edu.cn"); err != nil {
		t.Fatalf("更新配置失败: %v", err)
	}
	if got := service.EmailSuffix(ctx); got != "@smail.njust.edu.cn" {
		t.Fatalf("热更新未生效: %s", got)
	}

	if err := service.Set(ctx, KeyAllowedSchoolHosts, "bkjw.njust.edu.cn, ehall2.njust.edu.cn , ehall.njust.edu.cn"); err != nil {
		t.Fatalf("更新白名单失败: %v", err)
	}
	hosts := service.AllowedSchoolHosts(ctx)
	if len(hosts) != 3 || hosts[2] != "ehall.njust.edu.cn" {
		t.Fatalf("白名单未规范化: %v", hosts)
	}

	if err := service.Set(ctx, KeySMTPMockEnabled, "true"); err != nil {
		t.Fatalf("开启 Mock 失败: %v", err)
	}
	if !service.SMTP(ctx).Mock {
		t.Fatal("Mock 开关未生效")
	}
}

func TestValidationRejectsBadValues(t *testing.T) {
	ctx := context.Background()
	service := newTestService(t)

	cases := map[string]string{
		KeyEmailSuffix:         "njust.edu.cn",
		KeySchoolAuthBaseURL:   "ids.njust.edu.cn",
		KeyAllowedSchoolHosts:  "https://bkjw.njust.edu.cn",
		KeySMTPPort:            "70000",
		KeySMTPMockEnabled:     "yes",
		KeySessionTTLHours:     "0",
		KeyEmailCodeTTLMinutes: "0",
	}
	for key, value := range cases {
		if err := service.Set(ctx, key, value); err == nil {
			t.Fatalf("键 %s 取值 %q 应当被拒绝", key, value)
		}
	}

	if err := service.Set(ctx, "unknown.key", "x"); err == nil {
		t.Fatal("未知配置键应当被拒绝")
	}
}

func TestSecretKeepsValueWhenBlank(t *testing.T) {
	ctx := context.Background()
	service := newTestService(t)

	if err := service.Set(ctx, KeySMTPPassword, ""); err != nil {
		t.Fatalf("空白密钥应视为不修改: %v", err)
	}
	if got := service.SMTP(ctx).Password; got != "initial-secret" {
		t.Fatalf("密钥被意外清空: %s", got)
	}

	if err := service.Set(ctx, KeySMTPPassword, "rotated-secret"); err != nil {
		t.Fatalf("轮换密钥失败: %v", err)
	}
	if got := service.SMTP(ctx).Password; got != "rotated-secret" {
		t.Fatalf("密钥未更新: %s", got)
	}
}

func TestItemsMaskSecrets(t *testing.T) {
	ctx := context.Background()
	service := newTestService(t)

	items, err := service.Items(ctx)
	if err != nil {
		t.Fatalf("读取配置失败: %v", err)
	}
	for _, item := range items {
		if item.Key != KeySMTPPassword {
			continue
		}
		if !item.Secret {
			t.Fatal("SMTP 授权码应标记为密钥")
		}
		if strings.Contains(item.Value, "initial-secret") {
			t.Fatalf("配置列表泄露了密钥明文: %s", item.Value)
		}
		return
	}
	t.Fatal("未返回 smtp.password 配置项")
}

func TestConcurrentReadWrite(t *testing.T) {
	ctx := context.Background()
	service := newTestService(t)

	var wait sync.WaitGroup
	for i := 0; i < 8; i++ {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			for j := 0; j < 20; j++ {
				_ = service.EmailSuffix(ctx)
				_ = service.AllowedSchoolHosts(ctx)
				if index%2 == 0 {
					_ = service.Set(ctx, KeyEmailCodeCooldownSecs, "30")
				}
			}
		}(i)
	}
	wait.Wait()

	if got := service.EmailCodeCooldown(ctx).Seconds(); got != 30 {
		t.Fatalf("并发读写后取值错误: %v", got)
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
