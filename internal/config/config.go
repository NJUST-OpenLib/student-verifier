package config

import (
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"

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
	SchoolAuthBaseURL  string
	AllowedSchoolHosts []string
	EmailSuffix        string
	SMTPHost           string
	SMTPPort           int
	SMTPUsername       string
	SMTPPassword       string
	SMTPFrom           string
}

// Config 保存进程启动时读取的一次性配置。
type Config struct {
	AppEnv          string
	Port            int
	ListenHost      string
	PublicBaseURL   string
	SQLitePath      string
	LogLevel        string
	SessionSecret   string
	EphemeralSecret bool
	AdminStudentIDs []string
	Casdoor         Casdoor
	Seed            SettingsSeed
	EnvFile         string

	// AllowedOrigins 是浏览器跨域访问时允许的 Origin 列表（scheme://host[:port]）。
	// 未配置时仅允许 PublicBaseURL 自身；PublicBaseURL 总是会被补进列表。
	AllowedOrigins []string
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
		ListenHost:    env("LISTEN_HOST", "127.0.0.1"),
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
			SchoolAuthBaseURL: strings.TrimRight(env("SCHOOL_AUTH_BASE_URL",
				env("CAS_BASE_URL", "https://ids.njust.edu.cn/authserver")), "/"),
			AllowedSchoolHosts: splitList(env("ALLOWED_SCHOOL_HOSTS",
				env("ALLOWED_CAS_HOSTS", "bkjw.njust.edu.cn,ehall2.njust.edu.cn"))),
			EmailSuffix:  strings.ToLower(strings.TrimSpace(env("ALLOWED_EMAIL_SUFFIX", "@njust.edu.cn"))),
			SMTPHost:     env("SMTP_HOST", ""),
			SMTPPort:     envInt("SMTP_PORT", 465),
			SMTPUsername: env("SMTP_USER", ""),
			SMTPPassword: env("SMTP_PASS", ""),
			SMTPFrom:     env("SMTP_FROM", ""),
		},
		AdminStudentIDs: splitList(env("ADMIN_STUDENT_IDS", "")),
		AllowedOrigins:  splitList(env("ALLOWED_ORIGINS", "")),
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
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// ListenAddr 返回 HTTP 服务实际监听的地址。
//
// 进程只应绑定回环地址，由本机反向代理（nginx 等）对外提供 HTTPS，管理面与
// 业务端口都不直接暴露到公网。LISTEN_HOST 未设置时同样按 127.0.0.1 处理。
func (c *Config) ListenAddr() string {
	host := c.ListenHost
	if host == "" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, strconv.Itoa(c.Port))
}

func (c *Config) validate() error {
	if c.Port < 1 || c.Port > 65535 {
		return fmt.Errorf("PORT 取值非法: %d", c.Port)
	}
	if c.ListenHost == "" {
		c.ListenHost = "127.0.0.1"
	}
	if net.ParseIP(c.ListenHost) == nil {
		return fmt.Errorf("LISTEN_HOST 必须是 IP 地址，当前为 %q", c.ListenHost)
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
	if err := requireAbsoluteHTTPURL("CAS_BASE_URL", c.Seed.SchoolAuthBaseURL); err != nil {
		return err
	}
	if !strings.HasPrefix(c.Seed.EmailSuffix, "@") {
		return fmt.Errorf("ALLOWED_EMAIL_SUFFIX 必须以 @ 开头，当前为 %q", c.Seed.EmailSuffix)
	}
	if c.Seed.SMTPPort < 1 || c.Seed.SMTPPort > 65535 {
		return fmt.Errorf("SMTP_PORT 取值非法: %d", c.Seed.SMTPPort)
	}
	return c.normalizeOrigins()
}

// normalizeOrigins 规范化跨域允许来源并补齐 PublicBaseURL。
//
// 允许来源只写 scheme://host[:port]，不接受路径、查询串与通配符：浏览器发出的
// Origin 头从不带路径，写路径只会让人误以为能按页面粒度放行。
func (c *Config) normalizeOrigins() error {
	base, err := normalizeOrigin(c.PublicBaseURL)
	if err != nil {
		return fmt.Errorf("PUBLIC_BASE_URL 无法作为跨域来源: %w", err)
	}
	seen := make(map[string]struct{}, len(c.AllowedOrigins)+1)
	result := make([]string, 0, len(c.AllowedOrigins)+1)
	for _, raw := range c.AllowedOrigins {
		origin, err := normalizeOrigin(raw)
		if err != nil {
			return fmt.Errorf("ALLOWED_ORIGINS 中 %q 非法: %w", raw, err)
		}
		if _, exists := seen[origin]; exists {
			continue
		}
		seen[origin] = struct{}{}
		result = append(result, origin)
	}
	if _, exists := seen[base]; !exists {
		result = append(result, base)
	}
	c.AllowedOrigins = result
	return nil
}

// CORSAllowedOrigins 返回实际用于校验的跨域来源列表。
//
// 直接构造 Config 而未经 Load 的调用方（例如单元测试）也能拿到至少包含
// PublicBaseURL 的列表，不会因为漏填 AllowedOrigins 而把同源访问也拒掉。
func (c *Config) CORSAllowedOrigins() []string {
	if len(c.AllowedOrigins) > 0 {
		return c.AllowedOrigins
	}
	base, err := normalizeOrigin(c.PublicBaseURL)
	if err != nil {
		return nil
	}
	return []string{base}
}

func normalizeOrigin(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("不能为空")
	}
	if strings.Contains(trimmed, "*") {
		return "", errors.New("不允许使用通配符")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("解析失败: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", errors.New("必须是 http 或 https 地址")
	}
	if parsed.Host == "" {
		return "", errors.New("缺少主机名")
	}
	if parsed.User != nil || (parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("只允许 scheme://host[:port]，不能带路径、查询串或片段")
	}
	return strings.ToLower(parsed.Scheme) + "://" + strings.ToLower(parsed.Host), nil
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
