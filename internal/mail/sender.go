package mail

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net"
	"net/smtp"
	"strings"
	"time"

	"github.com/njust-store/student-verifier/internal/settings"
)

// Message 是一封待发送邮件。
type Message struct {
	To      string
	Subject string
	Body    string
}

// Sender 按运行期配置发送邮件，支持调试用 Mock 模式。
type Sender struct {
	logger *slog.Logger
}

// NewSender 创建发信器。
func NewSender(logger *slog.Logger) *Sender {
	return &Sender{logger: logger}
}

// Send 发送邮件。Mock 模式下只记录日志，不产生网络请求。
func (s *Sender) Send(ctx context.Context, cfg settings.SMTPConfig, msg Message) error {
	if msg.To == "" {
		return errors.New("收件人为空")
	}
	if cfg.Mock {
		if s.logger != nil {
			s.logger.Info("Mock 发信，未连接 SMTP 服务器",
				slog.String("to", msg.To),
				slog.String("subject", msg.Subject),
				slog.Bool("mock", true),
			)
		}
		return nil
	}
	if cfg.Host == "" || cfg.Port < 1 {
		return errors.New("SMTP 服务器未配置")
	}
	if cfg.Username == "" || cfg.Password == "" {
		return errors.New("SMTP 账号或授权码未配置")
	}
	if cfg.From == "" {
		return errors.New("发件人未配置")
	}

	from := extractAddress(cfg.From)
	if from == "" {
		return errors.New("发件人地址解析失败")
	}

	raw := buildMessage(cfg.From, from, msg)
	deadline := time.Now().Add(20 * time.Second)

	connection, err := dial(ctx, cfg.Host, cfg.Port, deadline)
	if err != nil {
		return err
	}
	defer connection.Close()

	if err := connection.SetDeadline(deadline); err != nil {
		return fmt.Errorf("设置连接超时失败: %w", err)
	}

	client, err := smtp.NewClient(connection, cfg.Host)
	if err != nil {
		return fmt.Errorf("建立 SMTP 会话失败: %w", err)
	}
	defer client.Close()

	if cfg.Port != 465 {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(&tls.Config{ServerName: cfg.Host, MinVersion: tls.VersionTLS12}); err != nil {
				return fmt.Errorf("STARTTLS 握手失败: %w", err)
			}
		}
	}

	if ok, _ := client.Extension("AUTH"); ok {
		auth := smtp.PlainAuth("", cfg.Username, cfg.Password, cfg.Host)
		if err := client.Auth(auth); err != nil {
			return fmt.Errorf("SMTP 认证失败: %w", err)
		}
	}

	if err := client.Mail(from); err != nil {
		return fmt.Errorf("设置发件人失败: %w", err)
	}
	if err := client.Rcpt(msg.To); err != nil {
		return fmt.Errorf("设置收件人失败: %w", err)
	}

	writer, err := client.Data()
	if err != nil {
		return fmt.Errorf("开始写入邮件内容失败: %w", err)
	}
	if _, err := writer.Write(raw); err != nil {
		writer.Close()
		return fmt.Errorf("写入邮件内容失败: %w", err)
	}
	if err := writer.Close(); err != nil {
		return fmt.Errorf("提交邮件内容失败: %w", err)
	}
	if err := client.Quit(); err != nil {
		return fmt.Errorf("关闭 SMTP 会话失败: %w", err)
	}
	return nil
}

func dial(ctx context.Context, host string, port int, deadline time.Time) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: 10 * time.Second, Deadline: deadline}
	address := net.JoinHostPort(host, fmt.Sprintf("%d", port))

	if port == 465 {
		tlsDialer := &tls.Dialer{
			NetDialer: dialer,
			Config:    &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12},
		}
		connection, err := tlsDialer.DialContext(ctx, "tcp", address)
		if err != nil {
			return nil, fmt.Errorf("连接 SMTP 服务器失败: %w", err)
		}
		return connection, nil
	}

	connection, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, fmt.Errorf("连接 SMTP 服务器失败: %w", err)
	}
	return connection, nil
}

func buildMessage(header, envelope string, msg Message) []byte {
	fromHeader := header
	if fromHeader == "" {
		fromHeader = envelope
	}

	var builder strings.Builder
	builder.WriteString("From: " + fromHeader + "\r\n")
	builder.WriteString("To: " + msg.To + "\r\n")
	builder.WriteString("Subject: " + mime.QEncoding.Encode("UTF-8", msg.Subject) + "\r\n")
	builder.WriteString("Date: " + time.Now().UTC().Format(time.RFC1123Z) + "\r\n")
	builder.WriteString("MIME-Version: 1.0\r\n")
	builder.WriteString("Content-Type: text/html; charset=UTF-8\r\n")
	builder.WriteString("Content-Transfer-Encoding: 8bit\r\n")
	builder.WriteString("\r\n")
	builder.WriteString(msg.Body)
	return []byte(builder.String())
}

func extractAddress(raw string) string {
	if index := strings.LastIndex(raw, "<"); index >= 0 {
		if end := strings.Index(raw[index:], ">"); end > 0 {
			return strings.TrimSpace(raw[index+1 : index+end])
		}
	}
	return strings.TrimSpace(raw)
}
