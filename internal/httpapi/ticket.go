package httpapi

import (
	"errors"
	"net/url"
	"strings"
)

const (
	maxTicketLength  = 512
	maxServiceLength = 2048
	maxRawURLLength  = 4096
)

// ticketInput 是校园票据的入参。
// 支持三种写法：rawUrl、raw_url，以及 ticket 与 service 分开提供。
type ticketInput struct {
	Ticket      string `json:"ticket"`
	Service     string `json:"service"`
	RawURL      string `json:"rawUrl"`
	RawURLAlias string `json:"raw_url"`
}

// resolve 返回最终的 ticket 与 service。
// 提供回跳地址时以其为准，显式字段只用于一致性校验。
func (in ticketInput) resolve() (string, string, error) {
	raw := strings.TrimSpace(in.RawURL)
	if raw == "" {
		raw = strings.TrimSpace(in.RawURLAlias)
	}

	if raw == "" {
		ticket := strings.TrimSpace(in.Ticket)
		service := strings.TrimSpace(in.Service)
		if ticket == "" {
			return "", "", errors.New("请提供回跳地址，或同时提供 ticket 与 service")
		}
		if service == "" {
			return "", "", errors.New("缺少 service 参数")
		}
		if len(ticket) > maxTicketLength {
			return "", "", errors.New("ticket 长度超出限制")
		}
		if len(service) > maxServiceLength {
			return "", "", errors.New("service 长度超出限制")
		}
		return ticket, service, nil
	}

	if len(raw) > maxRawURLLength {
		return "", "", errors.New("回跳地址长度超出限制")
	}

	ticket, service, err := splitRawURL(raw)
	if err != nil {
		return "", "", err
	}

	if given := strings.TrimSpace(in.Ticket); given != "" && given != ticket {
		return "", "", errors.New("回跳地址中的 ticket 与 ticket 字段不一致")
	}
	if given := strings.TrimSpace(in.Service); given != "" && !sameServiceURL(given, service) {
		return "", "", errors.New("回跳地址中的 service 与 service 字段不一致")
	}
	return ticket, service, nil
}

// splitRawURL 从回跳地址中剥离 ticket 参数，剩余地址即为 service。
// 按 & 切分原始查询串，不重新编码，避免改变 service 的既有形态。
func splitRawURL(raw string) (string, string, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", "", errors.New("回跳地址格式不正确")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", "", errors.New("回跳地址必须是 http 或 https 地址")
	}
	if parsed.Host == "" {
		return "", "", errors.New("回跳地址缺少主机名")
	}
	if parsed.User != nil {
		return "", "", errors.New("回跳地址不允许包含用户信息")
	}

	// 片段不会发送到服务端，核销时不应出现在 service 中。
	parsed.Fragment = ""
	parsed.RawFragment = ""

	ticket := parsed.Query().Get("ticket")
	if ticket == "" {
		return "", "", errors.New("回跳地址中缺少 ticket 参数")
	}
	if len(ticket) > maxTicketLength {
		return "", "", errors.New("ticket 长度超出限制")
	}

	kept := make([]string, 0, 4)
	for _, pair := range strings.Split(parsed.RawQuery, "&") {
		if pair == "" {
			continue
		}
		key := pair
		if index := strings.IndexByte(pair, '='); index >= 0 {
			key = pair[:index]
		}
		if unescaped, err := url.QueryUnescape(key); err == nil {
			key = unescaped
		}
		if key == "ticket" {
			continue
		}
		kept = append(kept, pair)
	}
	parsed.RawQuery = strings.Join(kept, "&")

	service := parsed.String()
	if len(service) > maxServiceLength {
		return "", "", errors.New("service 长度超出限制")
	}
	return ticket, service, nil
}

// sameServiceURL 比较两个 service 地址，忽略末尾斜杠差异。
func sameServiceURL(left, right string) bool {
	return strings.TrimRight(strings.TrimSpace(left), "/") == strings.TrimRight(strings.TrimSpace(right), "/")
}
