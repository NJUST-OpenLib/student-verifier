package settings

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/njust-store/student-verifier/internal/config"
	"github.com/njust-store/student-verifier/internal/db"
	"github.com/patrickmn/go-cache"
)

// 配置键常量。所有运行期可调参数以键值形式存放在 system_settings 表。
const (
	KeySchoolAuthBaseURL     = "cas.base_url"
	KeyAllowedSchoolHosts    = "cas.allowed_hosts"
	KeyEmailSuffix           = "email.allowed_suffix"
	KeySMTPHost              = "smtp.host"
	KeySMTPPort              = "smtp.port"
	KeySMTPUsername          = "smtp.username"
	KeySMTPPassword          = "smtp.password"
	KeySMTPFrom              = "smtp.from"
	KeySMTPMockEnabled       = "smtp.mock_enabled"
	KeySessionTTLHours       = "auth.session_ttl_hours"
	KeyEmailCodeTTLMinutes   = "auth.email_code_ttl_minutes"
	KeyEmailCodeMaxAttempts  = "auth.email_code_max_attempts"
	KeyEmailCodeCooldownSecs = "auth.email_code_cooldown_seconds"
	KeyTicketRetentionHours  = "security.ticket_retention_hours"
)

const cacheTTL = 5 * time.Minute

// SMTPConfig 是发信配置的运行期快照。
type SMTPConfig struct {
	Host     string
	Port     int
	Username string
	Password string
	From     string
	Mock     bool
}

// Item 用于后台展示，密钥类字段不会返回明文。
type Item struct {
	Key       string `json:"key"`
	Value     string `json:"value"`
	Secret    bool   `json:"secret"`
	UpdatedAt string `json:"updatedAt"`
}

var secretKeys = map[string]struct{}{
	KeySMTPPassword: {},
}

// Service 提供带缓存的配置读取与热更新。
// 写入成功后立即失效缓存，读取方在下一个请求即可看到新值，无需重启进程。
type Service struct {
	mu     sync.Mutex
	db     *sql.DB
	cache  *cache.Cache
	seed   map[string]string
	logger *slog.Logger
}

// New 初始化配置服务：补齐缺失键的默认值，并预热缓存。
func New(ctx context.Context, handle *sql.DB, seedConfig config.SettingsSeed, logger *slog.Logger) (*Service, error) {
	service := &Service{
		db:     handle,
		cache:  cache.New(cacheTTL, 10*time.Minute),
		seed:   buildSeed(seedConfig),
		logger: logger,
	}
	if err := service.ensureDefaults(ctx); err != nil {
		return nil, err
	}
	return service, nil
}

func buildSeed(cfg config.SettingsSeed) map[string]string {
	return map[string]string{
		KeySchoolAuthBaseURL:     strings.TrimRight(cfg.SchoolAuthBaseURL, "/"),
		KeyAllowedSchoolHosts:    strings.Join(cfg.AllowedSchoolHosts, ","),
		KeyEmailSuffix:           cfg.EmailSuffix,
		KeySMTPHost:              cfg.SMTPHost,
		KeySMTPPort:              strconv.Itoa(cfg.SMTPPort),
		KeySMTPUsername:          cfg.SMTPUsername,
		KeySMTPPassword:          cfg.SMTPPassword,
		KeySMTPFrom:              cfg.SMTPFrom,
		KeySMTPMockEnabled:       "false",
		KeySessionTTLHours:       "12",
		KeyEmailCodeTTLMinutes:   "10",
		KeyEmailCodeMaxAttempts:  "5",
		KeyEmailCodeCooldownSecs: "60",
		KeyTicketRetentionHours:  "72",
	}
}

func (s *Service) ensureDefaults(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("初始化配置失败: %w", err)
	}
	defer tx.Rollback()

	now := db.NowText()
	for key, value := range s.seed {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO system_settings (key, value, updated_at) VALUES (?, ?, ?)
			 ON CONFLICT(key) DO NOTHING`,
			key, value, now,
		); err != nil {
			return fmt.Errorf("写入默认配置 %s 失败: %w", key, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交默认配置失败: %w", err)
	}
	return nil
}

// Get 读取单个配置项，命中缓存时直接返回。
func (s *Service) Get(ctx context.Context, key string) (string, error) {
	if cached, ok := s.cache.Get(key); ok {
		if value, ok := cached.(string); ok {
			return value, nil
		}
	}

	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = ?`, key).Scan(&value)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			if fallback, ok := s.seed[key]; ok {
				return fallback, nil
			}
			return "", fmt.Errorf("未知配置项 %s", key)
		}
		return "", fmt.Errorf("读取配置 %s 失败: %w", key, err)
	}
	s.cache.SetDefault(key, value)
	return value, nil
}

func (s *Service) GetInt(ctx context.Context, key string, fallback int) int {
	raw, err := s.Get(ctx, key)
	if err != nil {
		return fallback
	}
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return fallback
	}
	return value
}

// SchoolAuthBaseURL 返回学校系统服务地址。
func (s *Service) SchoolAuthBaseURL(ctx context.Context) string {
	value, err := s.Get(ctx, KeySchoolAuthBaseURL)
	if err != nil {
		return strings.TrimRight(s.seed[KeySchoolAuthBaseURL], "/")
	}
	return strings.TrimRight(value, "/")
}

// AllowedSchoolHosts 返回允许核销票据的 service 主机白名单。
func (s *Service) AllowedSchoolHosts(ctx context.Context) []string {
	raw, err := s.Get(ctx, KeyAllowedSchoolHosts)
	if err != nil {
		raw = s.seed[KeyAllowedSchoolHosts]
	}
	parts := strings.Split(raw, ",")
	hosts := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.ToLower(strings.TrimSpace(part))
		if trimmed != "" {
			hosts = append(hosts, trimmed)
		}
	}
	return hosts
}

// EmailSuffix 返回允许验证的教育邮箱后缀，形如 @njust.edu.cn。
func (s *Service) EmailSuffix(ctx context.Context) string {
	value, err := s.Get(ctx, KeyEmailSuffix)
	if err != nil {
		return s.seed[KeyEmailSuffix]
	}
	return strings.ToLower(strings.TrimSpace(value))
}

// SMTP 返回当前发信配置。
func (s *Service) SMTP(ctx context.Context) SMTPConfig {
	port := s.GetInt(ctx, KeySMTPPort, 465)
	host, _ := s.Get(ctx, KeySMTPHost)
	username, _ := s.Get(ctx, KeySMTPUsername)
	password, _ := s.Get(ctx, KeySMTPPassword)
	from, _ := s.Get(ctx, KeySMTPFrom)
	mockRaw, _ := s.Get(ctx, KeySMTPMockEnabled)
	return SMTPConfig{
		Host:     strings.TrimSpace(host),
		Port:     port,
		Username: strings.TrimSpace(username),
		Password: password,
		From:     strings.TrimSpace(from),
		Mock:     strings.EqualFold(strings.TrimSpace(mockRaw), "true"),
	}
}

// SessionTTL 返回登录态有效期。
func (s *Service) SessionTTL(ctx context.Context) time.Duration {
	hours := s.GetInt(ctx, KeySessionTTLHours, 12)
	if hours <= 0 || hours > 720 {
		hours = 12
	}
	return time.Duration(hours) * time.Hour
}

// EmailCodeTTL 返回邮箱验证码有效期。
func (s *Service) EmailCodeTTL(ctx context.Context) time.Duration {
	minutes := s.GetInt(ctx, KeyEmailCodeTTLMinutes, 10)
	if minutes <= 0 || minutes > 120 {
		minutes = 10
	}
	return time.Duration(minutes) * time.Minute
}

// EmailCodeMaxAttempts 返回单个验证码允许的最大校验次数。
func (s *Service) EmailCodeMaxAttempts(ctx context.Context) int {
	attempts := s.GetInt(ctx, KeyEmailCodeMaxAttempts, 5)
	if attempts <= 0 || attempts > 20 {
		attempts = 5
	}
	return attempts
}

// EmailCodeCooldown 返回同一用户两次发信的冷却时间。
func (s *Service) EmailCodeCooldown(ctx context.Context) time.Duration {
	seconds := s.GetInt(ctx, KeyEmailCodeCooldownSecs, 60)
	if seconds < 0 || seconds > 3600 {
		seconds = 60
	}
	return time.Duration(seconds) * time.Second
}

// TicketRetention 返回学校票据记录的保留时长，用于定期清理。
func (s *Service) TicketRetention(ctx context.Context) time.Duration {
	hours := s.GetInt(ctx, KeyTicketRetentionHours, 72)
	if hours <= 0 || hours > 720 {
		hours = 72
	}
	return time.Duration(hours) * time.Hour
}

// Set 校验并写入单个配置项，写入成功后立即失效缓存。
func (s *Service) Set(ctx context.Context, key, value string) error {
	return s.SetMany(ctx, map[string]string{key: value})
}

// SetMany 批量写入配置项。密钥类字段传入空字符串表示保持原值。
func (s *Service) SetMany(ctx context.Context, updates map[string]string) error {
	if len(updates) == 0 {
		return errors.New("没有需要更新的配置项")
	}

	normalized := make(map[string]string, len(updates))
	for key, value := range updates {
		if _, ok := s.seed[key]; !ok {
			return fmt.Errorf("不支持修改的配置项: %s", key)
		}
		if _, isSecret := secretKeys[key]; isSecret && strings.TrimSpace(value) == "" {
			continue
		}
		cleaned, err := validateValue(key, value)
		if err != nil {
			return err
		}
		normalized[key] = cleaned
	}
	if len(normalized) == 0 {
		// 全部为密钥类字段的空值提交，按“保持原值”处理，不视为错误。
		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("更新配置失败: %w", err)
	}
	defer tx.Rollback()

	now := db.NowText()
	for key, value := range normalized {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO system_settings (key, value, updated_at) VALUES (?, ?, ?)
			 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			key, value, now,
		); err != nil {
			return fmt.Errorf("写入配置 %s 失败: %w", key, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交配置失败: %w", err)
	}

	for key := range normalized {
		s.cache.Delete(key)
	}
	if s.logger != nil {
		keys := make([]string, 0, len(normalized))
		for key := range normalized {
			keys = append(keys, key)
		}
		s.logger.Info("运行期配置已更新", slog.Any("keys", keys))
	}
	return nil
}

// Items 返回全部配置项，密钥类字段脱敏。
func (s *Service) Items(ctx context.Context) ([]Item, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT key, value, updated_at FROM system_settings ORDER BY key ASC`)
	if err != nil {
		return nil, fmt.Errorf("查询配置失败: %w", err)
	}
	defer rows.Close()

	items := make([]Item, 0, len(s.seed))
	for rows.Next() {
		var item Item
		if err := rows.Scan(&item.Key, &item.Value, &item.UpdatedAt); err != nil {
			return nil, fmt.Errorf("读取配置失败: %w", err)
		}
		if _, isSecret := secretKeys[item.Key]; isSecret {
			item.Secret = true
			if item.Value != "" {
				item.Value = "******"
			}
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历配置失败: %w", err)
	}
	return items, nil
}

// Keys 返回全部可配置键，供后台表单渲染。
func (s *Service) Keys() []string {
	keys := make([]string, 0, len(s.seed))
	for key := range s.seed {
		keys = append(keys, key)
	}
	return keys
}

func validateValue(key, raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if len(value) > 512 {
		return "", fmt.Errorf("%s 取值过长，最多 512 个字符", key)
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("%s 不允许包含控制字符", key)
		}
	}

	switch key {
	case KeySchoolAuthBaseURL:
		parsed, err := url.Parse(value)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return "", errors.New("cas.base_url 必须是合法的 http 或 https 地址")
		}
		return strings.TrimRight(value, "/"), nil

	case KeyAllowedSchoolHosts:
		hosts, err := parseHostList(value)
		if err != nil {
			return "", err
		}
		if len(hosts) == 0 {
			return "", errors.New("cas.allowed_hosts 至少需要一个域名")
		}
		return strings.Join(hosts, ","), nil

	case KeyEmailSuffix:
		lowered := strings.ToLower(value)
		if !strings.HasPrefix(lowered, "@") || len(lowered) < 4 {
			return "", errors.New("email.allowed_suffix 必须以 @ 开头，例如 @njust.edu.cn")
		}
		if strings.ContainsAny(lowered, " /\\") {
			return "", errors.New("email.allowed_suffix 不允许包含空格或斜杠")
		}
		return lowered, nil

	case KeySMTPPort:
		port, err := strconv.Atoi(value)
		if err != nil || port < 1 || port > 65535 {
			return "", errors.New("smtp.port 必须是 1 到 65535 之间的整数")
		}
		return strconv.Itoa(port), nil

	case KeySMTPMockEnabled:
		if value != "true" && value != "false" {
			return "", errors.New("smtp.mock_enabled 只能是 true 或 false")
		}
		return value, nil

	case KeySessionTTLHours:
		hours, err := strconv.Atoi(value)
		if err != nil || hours < 1 || hours > 720 {
			return "", errors.New("auth.session_ttl_hours 必须是 1 到 720 之间的整数")
		}
		return strconv.Itoa(hours), nil

	case KeyEmailCodeTTLMinutes:
		minutes, err := strconv.Atoi(value)
		if err != nil || minutes < 1 || minutes > 120 {
			return "", errors.New("auth.email_code_ttl_minutes 必须是 1 到 120 之间的整数")
		}
		return strconv.Itoa(minutes), nil

	case KeyEmailCodeMaxAttempts:
		attempts, err := strconv.Atoi(value)
		if err != nil || attempts < 1 || attempts > 20 {
			return "", errors.New("auth.email_code_max_attempts 必须是 1 到 20 之间的整数")
		}
		return strconv.Itoa(attempts), nil

	case KeyEmailCodeCooldownSecs:
		seconds, err := strconv.Atoi(value)
		if err != nil || seconds < 0 || seconds > 3600 {
			return "", errors.New("auth.email_code_cooldown_seconds 必须是 0 到 3600 之间的整数")
		}
		return strconv.Itoa(seconds), nil

	case KeyTicketRetentionHours:
		hours, err := strconv.Atoi(value)
		if err != nil || hours < 1 || hours > 720 {
			return "", errors.New("security.ticket_retention_hours 必须是 1 到 720 之间的整数")
		}
		return strconv.Itoa(hours), nil

	case KeySMTPHost, KeySMTPUsername:
		if value != "" && strings.ContainsAny(value, " /\\") {
			return "", fmt.Errorf("%s 不允许包含空格或斜杠", key)
		}
		return value, nil

	case KeySMTPFrom:
		if value == "" {
			return "", errors.New("smtp.from 不能为空")
		}
		return value, nil

	case KeySMTPPassword:
		if value == "" {
			return "", errors.New("smtp.password 不能为空")
		}
		return value, nil
	}
	return value, nil
}

func parseHostList(raw string) ([]string, error) {
	parts := strings.Split(raw, ",")
	hosts := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		host := strings.ToLower(strings.TrimSpace(part))
		if host == "" {
			continue
		}
		if strings.ContainsAny(host, "/:@ ") {
			return nil, fmt.Errorf("非法域名 %q，只允许主机名，不带协议与端口", host)
		}
		if !strings.Contains(host, ".") {
			return nil, fmt.Errorf("非法域名 %q，必须包含点号", host)
		}
		if _, exists := seen[host]; exists {
			continue
		}
		seen[host] = struct{}{}
		hosts = append(hosts, host)
	}
	if len(hosts) > 32 {
		return nil, errors.New("cas.allowed_hosts 最多允许 32 个域名")
	}
	return hosts, nil
}
