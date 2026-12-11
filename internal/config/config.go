package config

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

const (
	EnvDevelopment = "development"
	EnvProduction  = "production"
)

// Casdoor 保存访问 Casdoor 服务所需的引导配置。
type Casdoor struct {
	Endpoint     string
	ClientID     string
	ClientSecret string
	Organization string
	Application  string
	Certificate  string
}

// SettingsSeed 保存写入 system_settings 表的初始值。
// 这些值只在对应键不存在时写入数据库，之后由后台接口维护。
type SettingsSeed struct {
	CASBaseURL      string
	CASAllowedHosts []string
	EmailSuffix     string
	SMTPHost        string
	SMTPPort        int
	SMTPUsername    string
	SMTPPassword    string
	SMTPFrom        string
}

// SSOClient 是一个允许用一次性 ticket 换取身份的下游服务。
//
// Secret 只用于服务端到服务端的 exchange 认证，绝不下发给 App。
type SSOClient struct {
	ID          string
	Secret      string
	Name        string
	RedirectURL string
}

// SSO 是“梨课程登录态 -> 第三方 WebView”的一次性票据配置。
type SSO struct {
	Clients      map[string]SSOClient
	TicketTTL    time.Duration
	UserIDSecret string
}

// Config 保存进程启动时读取的一次性配置。
type Config struct {
	AppEnv          string
	Port            int
	PublicBaseURL   string
	SQLitePath      string
	LogLevel        string
	SessionSecret   string
	EphemeralSecret bool
	AdminStudentIDs []string
	Casdoor         Casdoor
	Seed            SettingsSeed
	SSO             SSO
	EnvFile         string
}

// Load 读取 .env 并校验引导配置。
// 查找顺序为工作目录下的 .env、env/.env，先命中者生效。
func Load() (*Config, error) {
	envFile := ""
	for _, candidate := range []string{".env", "env/.env"} {
		if _, err := os.Stat(candidate); err == nil {
			if err := godotenv.Load(candidate); err != nil {
				return nil, fmt.Errorf("读取 %s 失败: %w", candidate, err)
			}
			envFile = candidate
			break
		}
	}

	cfg := &Config{
		AppEnv:        strings.ToLower(env("APP_ENV", EnvDevelopment)),
		Port:          envInt("PORT", 8080),
		PublicBaseURL: strings.TrimRight(env("PUBLIC_BASE_URL", "http://localhost:8080"), "/"),
		SQLitePath:    env("SQLITE_PATH", "./data/student_verifier.db"),
		LogLevel:      strings.ToLower(env("LOG_LEVEL", "info")),
		SessionSecret: env("SESSION_SECRET", ""),
		EnvFile:       envFile,
		Casdoor: Casdoor{
			Endpoint:     strings.TrimRight(env("CASDOOR_ENDPOINT", ""), "/"),
			ClientID:     env("CASDOOR_CLIENT_ID", ""),
			ClientSecret: env("CASDOOR_CLIENT_SECRET", ""),
			Organization: env("CASDOOR_ORGANIZATION_NAME", ""),
			Application:  env("CASDOOR_APPLICATION_NAME", ""),
			Certificate:  normalizePEM(env("CASDOOR_CERTIFICATE", "")),
		},
		Seed: SettingsSeed{
			CASBaseURL:      strings.TrimRight(env("CAS_BASE_URL", "https://ids.njust.edu.cn/authserver"), "/"),
			CASAllowedHosts: splitList(env("ALLOWED_CAS_HOSTS", "bkjw.njust.edu.cn,ehall2.njust.edu.cn")),
			EmailSuffix:     strings.ToLower(strings.TrimSpace(env("ALLOWED_EMAIL_SUFFIX", "@njust.edu.cn"))),
			SMTPHost:        env("SMTP_HOST", ""),
			SMTPPort:        envInt("SMTP_PORT", 465),
			SMTPUsername:    env("SMTP_USER", ""),
			SMTPPassword:    env("SMTP_PASS", ""),
			SMTPFrom:        env("SMTP_FROM", ""),
		},
		AdminStudentIDs: splitList(env("ADMIN_STUDENT_IDS", "")),
	}

	if cfg.SessionSecret == "" {
		if cfg.AppEnv == EnvProduction {
			return nil, errors.New("生产环境必须配置 SESSION_SECRET，长度不少于 32 字节")
		}
		secret, err := randomSecret()
		if err != nil {
			return nil, err
		}
		cfg.SessionSecret = secret
		cfg.EphemeralSecret = true
	}

	if len(cfg.SessionSecret) < 32 {
		return nil, fmt.Errorf("SESSION_SECRET 长度不足，当前 %d 字节，要求不少于 32 字节", len(cfg.SessionSecret))
	}
	sso, err := loadSSO(env("SSO_CLIENTS", ""), cfg.SessionSecret, envInt("SSO_TICKET_TTL_SECONDS", 60))
	if err != nil {
		return nil, err
	}
	cfg.SSO = sso
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) validate() error {
	if c.Port < 1 || c.Port > 65535 {
		return fmt.Errorf("PORT 取值非法: %d", c.Port)
	}
	if err := requireAbsoluteHTTPURL("PUBLIC_BASE_URL", c.PublicBaseURL); err != nil {
		return err
	}
	if c.SQLitePath == "" {
		return errors.New("SQLITE_PATH 不能为空")
	}
	if err := requireAbsoluteHTTPURL("CASDOOR_ENDPOINT", c.Casdoor.Endpoint); err != nil {
		return err
	}
	if c.Casdoor.ClientID == "" || c.Casdoor.ClientSecret == "" {
		return errors.New("CASDOOR_CLIENT_ID 与 CASDOOR_CLIENT_SECRET 不能为空")
	}
	if c.Casdoor.Organization == "" || c.Casdoor.Application == "" {
		return errors.New("CASDOOR_ORGANIZATION_NAME 与 CASDOOR_APPLICATION_NAME 不能为空")
	}
	if err := requireCertificate("CASDOOR_CERTIFICATE", c.Casdoor.Certificate); err != nil {
		return err
	}
	if err := requireAbsoluteHTTPURL("CAS_BASE_URL", c.Seed.CASBaseURL); err != nil {
		return err
	}
	if !strings.HasPrefix(c.Seed.EmailSuffix, "@") {
		return fmt.Errorf("ALLOWED_EMAIL_SUFFIX 必须以 @ 开头，当前为 %q", c.Seed.EmailSuffix)
	}
	if c.Seed.SMTPPort < 1 || c.Seed.SMTPPort > 65535 {
		return fmt.Errorf("SMTP_PORT 取值非法: %d", c.Seed.SMTPPort)
	}
	return nil
}

func requireAbsoluteHTTPURL(name, raw string) error {
	if raw == "" {
		return fmt.Errorf("%s 不能为空", name)
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%s 解析失败: %w", name, err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("%s 必须是 http 或 https 地址", name)
	}
	if parsed.Host == "" {
		return fmt.Errorf("%s 缺少主机名", name)
	}
	return nil
}

// loadSSO 解析 SSO_CLIENTS。格式：
//
//	clientId|clientSecret|显示名|https://service.example/sso?ticket={ticket}
//
// 多个客户端用英文逗号分隔；显示名与回跳地址可省略。
func loadSSO(raw, sessionSecret string, ttlSeconds int) (SSO, error) {
	out := SSO{
		Clients:   map[string]SSOClient{},
		TicketTTL: time.Duration(ttlSeconds) * time.Second,
	}
	if out.TicketTTL < 30*time.Second || out.TicketTTL > 5*time.Minute {
		return SSO{}, fmt.Errorf("SSO_TICKET_TTL_SECONDS 必须在 30 到 300 之间，当前 %d", ttlSeconds)
	}
	userIDSecret := env("SSO_USER_ID_SECRET", "")
	if userIDSecret == "" {
		sum := sha256.Sum256([]byte("sso-user-id|" + sessionSecret))
		userIDSecret = hex.EncodeToString(sum[:])
	}
	out.UserIDSecret = userIDSecret

	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		parts := strings.Split(entry, "|")
		if len(parts) < 2 {
			return SSO{}, fmt.Errorf("SSO_CLIENTS 条目格式错误（至少需要 clientId|secret）: %q", entry)
		}
		id := strings.TrimSpace(parts[0])
		secret := strings.TrimSpace(parts[1])
		if id == "" || secret == "" {
			return SSO{}, fmt.Errorf("SSO_CLIENTS 的 clientId/secret 不能为空: %q", entry)
		}
		if len(secret) < 16 {
			return SSO{}, fmt.Errorf("SSO_CLIENTS 中 %s 的 secret 至少 16 个字符", id)
		}
		if _, exists := out.Clients[id]; exists {
			return SSO{}, fmt.Errorf("SSO_CLIENTS 中 clientId 重复: %s", id)
		}
		name := id
		if len(parts) >= 3 && strings.TrimSpace(parts[2]) != "" {
			name = strings.TrimSpace(parts[2])
		}
		redirect := ""
		if len(parts) >= 4 {
			redirect = strings.TrimSpace(parts[3])
			if redirect != "" {
				if !strings.Contains(redirect, "{ticket}") {
					return SSO{}, fmt.Errorf("SSO_CLIENTS 中 %s 的 redirectUrl 必须包含 {ticket} 占位符", id)
				}
				check := strings.ReplaceAll(redirect, "{ticket}", "ticket-value")
				if err := requireAbsoluteHTTPURL("SSO_CLIENTS."+id+".redirectUrl", check); err != nil {
					return SSO{}, err
				}
			}
		}
		out.Clients[id] = SSOClient{
			ID:          id,
			Secret:      secret,
			Name:        name,
			RedirectURL: redirect,
		}
	}
	return out, nil
}

func env(key, fallback string) string {
	if value, ok := os.LookupEnv(key); ok {
		return strings.TrimSpace(value)
	}
	return fallback
}

func envInt(key string, fallback int) int {
	raw, ok := os.LookupEnv(key)
	if !ok {
		return fallback
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return value
}

func splitList(raw string) []string {
	parts := strings.Split(raw, ",")
	result := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		if _, exists := seen[trimmed]; exists {
			continue
		}
		seen[trimmed] = struct{}{}
		result = append(result, trimmed)
	}
	return result
}

// requireCertificate 校验证书字段可被解析为 PEM 证书或公钥。
// 账号中心登录依赖它在本地校验访问令牌签名，格式错误会让回调必然失败，
// 因此在启动阶段直接拒绝，不留到用户登录时才暴露。
func requireCertificate(name, raw string) error {
	if raw == "" {
		return fmt.Errorf("%s 不能为空：账号中心登录依赖它校验访问令牌签名", name)
	}

	block, _ := pem.Decode([]byte(raw))
	if block == nil {
		return fmt.Errorf("%s 不是有效的 PEM 内容", name)
	}

	switch {
	case block.Type == "CERTIFICATE":
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return fmt.Errorf("%s 证书解析失败: %w", name, err)
		}
	case strings.Contains(block.Type, "PUBLIC KEY"):
		if _, err := x509.ParsePKIXPublicKey(block.Bytes); err != nil {
			if _, rsaErr := x509.ParsePKCS1PublicKey(block.Bytes); rsaErr != nil {
				return fmt.Errorf("%s 公钥解析失败: %w", name, err)
			}
		}
	default:
		return fmt.Errorf("%s 的 PEM 类型为 %q，需要证书或公钥", name, block.Type)
	}

	return nil
}

func normalizePEM(raw string) string {
	if raw == "" {
		return ""
	}
	return strings.ReplaceAll(raw, `\n`, "\n")
}

func randomSecret() (string, error) {
	buffer := make([]byte, 32)
	if _, err := rand.Read(buffer); err != nil {
		return "", fmt.Errorf("生成临时 SESSION_SECRET 失败: %w", err)
	}
	return hex.EncodeToString(buffer), nil
}
