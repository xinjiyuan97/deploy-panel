package systemsettings

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

func SendTestEmail(ctx context.Context, settings SMTPSettings, recipient string) error {
	if !settings.Enabled {
		return errors.New("SMTP 功能尚未启用")
	}
	if err := validateSMTP(settings); err != nil {
		return err
	}
	to, err := mail.ParseAddress(strings.TrimSpace(recipient))
	if err != nil {
		return errors.New("测试收件人格式不正确")
	}
	from, err := mail.ParseAddress(settings.FromAddress)
	if err != nil {
		return errors.New("发件邮箱格式不正确")
	}

	address := net.JoinHostPort(settings.Host, strconv.Itoa(settings.Port))
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return fmt.Errorf("连接 SMTP 服务器: %w", err)
	}
	defer conn.Close()

	tlsConfig := &tls.Config{ServerName: settings.Host, MinVersion: tls.VersionTLS12}
	if settings.TLSMode == "tls" {
		tlsConn := tls.Client(conn, tlsConfig)
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			return fmt.Errorf("SMTP TLS 握手: %w", err)
		}
		conn = tlsConn
	}

	client, err := smtp.NewClient(conn, settings.Host)
	if err != nil {
		return fmt.Errorf("初始化 SMTP 会话: %w", err)
	}
	defer client.Close()
	if settings.TLSMode == "starttls" {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return errors.New("SMTP 服务器不支持 STARTTLS")
		}
		if err := client.StartTLS(tlsConfig); err != nil {
			return fmt.Errorf("启动 STARTTLS: %w", err)
		}
	}
	if settings.Username != "" {
		if ok, _ := client.Extension("AUTH"); !ok {
			return errors.New("SMTP 服务器不支持身份认证")
		}
		if err := client.Auth(smtp.PlainAuth("", settings.Username, settings.Password, settings.Host)); err != nil {
			return fmt.Errorf("SMTP 身份认证: %w", err)
		}
	}
	if err := client.Mail(from.Address); err != nil {
		return fmt.Errorf("设置发件人: %w", err)
	}
	if err := client.Rcpt(to.Address); err != nil {
		return fmt.Errorf("设置收件人: %w", err)
	}
	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("开始发送邮件: %w", err)
	}

	fromHeader := &mail.Address{Name: settings.FromName, Address: from.Address}
	displayFrom := fromHeader.String()
	message := strings.Join([]string{
		"From: " + displayFrom,
		"To: " + to.String(),
		"Subject: " + mime.QEncoding.Encode("UTF-8", "Panel SMTP 配置测试"),
		"Date: " + time.Now().Format(time.RFC1123Z),
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=UTF-8",
		"Content-Transfer-Encoding: 8bit",
		"",
		"这是一封来自 Panel 的 SMTP 测试邮件。",
		"如果你收到了它，说明服务器连接、认证与发件人配置均可用。",
		"",
	}, "\r\n")
	if _, err := io.Copy(w, bufio.NewReader(strings.NewReader(message))); err != nil {
		_ = w.Close()
		return fmt.Errorf("写入邮件内容: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("提交邮件: %w", err)
	}
	if err := client.Quit(); err != nil {
		return fmt.Errorf("SMTP 会话结束异常: %w", err)
	}
	return nil
}
