package schoolauth

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrInvalidTicket 表示服务端拒绝了该票据，属于可预期的业务失败。
var ErrInvalidTicket = errors.New("票据核销未通过")

// ValidationResult 是票据核销成功后的身份信息。
type ValidationResult struct {
	StudentID  string
	Attributes map[string]string
}

// Validator 通过 学校系统 3.0 协议的 p3/serviceValidate 接口核销一次性票据。
// 服务地址通过 provider 每次请求实时获取，支持后台热更新。
type Validator struct {
	baseURL func(context.Context) string
	client  *http.Client
}

// NewValidator 创建票据核销客户端。
func NewValidator(baseURL func(context.Context) string, timeout time.Duration) *Validator {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &Validator{
		baseURL: baseURL,
		client: &http.Client{
			Timeout: timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// StaticBaseURL 返回固定服务地址的 provider，供测试与单机部署使用。
func StaticBaseURL(raw string) func(context.Context) string {
	trimmed := strings.TrimRight(raw, "/")
	return func(context.Context) string { return trimmed }
}

type jsonEnvelope struct {
	ServiceResponse struct {
		AuthenticationSuccess *struct {
			User       string                     `json:"user"`
			Attributes map[string]json.RawMessage `json:"attributes"`
		} `json:"authenticationSuccess"`
		AuthenticationFailure *struct {
			Code        string `json:"code"`
			Description string `json:"description"`
		} `json:"authenticationFailure"`
	} `json:"serviceResponse"`
}

type xmlEnvelope struct {
	XMLName          xml.Name `xml:"serviceResponse"`
	AuthenticationOK *struct {
		User string `xml:"user"`
	} `xml:"authenticationSuccess"`
	AuthenticationBad *struct {
		Code    string `xml:"code,attr"`
		Message string `xml:",chardata"`
	} `xml:"authenticationFailure"`
}

// Validate 使用指定 service 核销票据。
// 返回 ErrInvalidTicket 表示票据无效或已使用，其余错误表示上游不可用。
func (v *Validator) Validate(ctx context.Context, ticket, service string) (*ValidationResult, error) {
	if err := ValidateTicketFormat(ticket); err != nil {
		return nil, err
	}
	if service == "" {
		return nil, errors.New("service 不能为空")
	}

	endpoint := fmt.Sprintf("%s/p3/serviceValidate?service=%s&ticket=%s&format=JSON",
		strings.TrimRight(v.baseURL(ctx), "/"), url.QueryEscape(service), url.QueryEscape(ticket))

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("构建核销请求失败: %w", err)
	}
	request.Header.Set("Accept", "application/json, application/xml;q=0.9")

	response, err := v.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("请求统一身份认证服务失败: %w", err)
	}
	defer response.Body.Close()

	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("读取核销响应失败: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("核销接口返回状态码 %d", response.StatusCode)
	}
	return parseResponse(body)
}

func parseResponse(body []byte) (*ValidationResult, error) {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return nil, errors.New("核销响应为空")
	}

	if strings.HasPrefix(trimmed, "{") {
		return parseJSON([]byte(trimmed))
	}
	if strings.HasPrefix(trimmed, "<") {
		return parseXML([]byte(trimmed))
	}
	return nil, fmt.Errorf("无法识别的核销响应格式: %s", truncate(trimmed, 120))
}

func parseJSON(body []byte) (*ValidationResult, error) {
	var envelope jsonEnvelope
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, fmt.Errorf("解析核销响应失败: %w", err)
	}
	if failure := envelope.ServiceResponse.AuthenticationFailure; failure != nil {
		code := strings.TrimSpace(failure.Code)
		if code == "" {
			code = "UNKNOWN"
		}
		return nil, fmt.Errorf("%w: %s %s", ErrInvalidTicket, code, truncate(failure.Description, 200))
	}
	success := envelope.ServiceResponse.AuthenticationSuccess
	if success == nil {
		return nil, fmt.Errorf("%w: 响应缺少 authenticationSuccess 节点", ErrInvalidTicket)
	}
	studentID := strings.TrimSpace(success.User)
	if studentID == "" {
		return nil, fmt.Errorf("%w: 响应缺少用户标识", ErrInvalidTicket)
	}

	attributes := make(map[string]string, len(success.Attributes))
	for key, raw := range success.Attributes {
		attributes[key] = flattenAttribute(raw)
	}
	return &ValidationResult{StudentID: studentID, Attributes: attributes}, nil
}

func parseXML(body []byte) (*ValidationResult, error) {
	var envelope xmlEnvelope
	if err := xml.Unmarshal(body, &envelope); err != nil {
		return nil, fmt.Errorf("解析核销响应失败: %w", err)
	}
	if failure := envelope.AuthenticationBad; failure != nil {
		code := strings.TrimSpace(failure.Code)
		if code == "" {
			code = "UNKNOWN"
		}
		return nil, fmt.Errorf("%w: %s %s", ErrInvalidTicket, code, truncate(strings.TrimSpace(failure.Message), 200))
	}
	if envelope.AuthenticationOK == nil {
		return nil, fmt.Errorf("%w: 响应缺少 authenticationSuccess 节点", ErrInvalidTicket)
	}
	studentID := strings.TrimSpace(envelope.AuthenticationOK.User)
	if studentID == "" {
		return nil, fmt.Errorf("%w: 响应缺少用户标识", ErrInvalidTicket)
	}
	return &ValidationResult{StudentID: studentID, Attributes: map[string]string{}}, nil
}

func flattenAttribute(raw json.RawMessage) string {
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		return strings.Join(list, ",")
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err == nil {
		if bytes, err := json.Marshal(generic); err == nil {
			return string(bytes)
		}
	}
	return ""
}

// ValidateTicketFormat 校验票据字符集与长度，拦截明显畸形的输入。
func ValidateTicketFormat(ticket string) error {
	ticket = strings.TrimSpace(ticket)
	if ticket == "" {
		return errors.New("ticket 不能为空")
	}
	if len(ticket) > 512 {
		return errors.New("ticket 长度超出限制")
	}
	for _, r := range ticket {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '-', r == '_', r == '.', r == '~', r == '+', r == '/', r == '=':
		default:
			return errors.New("ticket 包含非法字符")
		}
	}
	return nil
}

// ValidateServiceURL 校验 service 地址，主机必须命中白名单，防止开放重定向。
func ValidateServiceURL(service string, allowedHosts []string) (*url.URL, error) {
	service = strings.TrimSpace(service)
	if service == "" {
		return nil, errors.New("service 不能为空")
	}
	if len(service) > 2048 {
		return nil, errors.New("service 长度超出限制")
	}
	parsed, err := url.Parse(service)
	if err != nil {
		return nil, fmt.Errorf("service 解析失败: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, errors.New("service 必须是 http 或 https 地址")
	}
	if parsed.User != nil {
		return nil, errors.New("service 不允许携带用户信息")
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "" {
		return nil, errors.New("service 缺少主机名")
	}
	if len(allowedHosts) == 0 {
		return nil, errors.New("未配置 service 域名白名单")
	}
	for _, allowed := range allowedHosts {
		if host == strings.ToLower(strings.TrimSpace(allowed)) {
			return parsed, nil
		}
	}
	return nil, fmt.Errorf("service 域名 %s 不在白名单内", host)
}

func truncate(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:limit] + "..."
}
