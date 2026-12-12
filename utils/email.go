package utils

import (
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"log"
	"net"
	"net/smtp"
	"os"
	"strconv"
	"strings"
	"time"
	"truerp/models"

	"github.com/google/uuid"
)

type EmailConfig struct {
	Host     string
	Port     int
	Username string
	Password string
	From     string
	FromName string
}

func GetEmailConfig() EmailConfig {
	port, _ := strconv.Atoi(os.Getenv("SMTP_PORT"))
	if port == 0 {
		port = 587
	}
	fromName := os.Getenv("SMTP_FROM_NAME")
	if fromName == "" {
		fromName = "TruERP"
	}
	return EmailConfig{
		Host:     strings.TrimSpace(os.Getenv("SMTP_HOST")),
		Port:     port,
		Username: strings.TrimSpace(os.Getenv("SMTP_USERNAME")),
		Password: os.Getenv("SMTP_PASSWORD"),
		From:     strings.TrimSpace(os.Getenv("SMTP_FROM_EMAIL")),
		FromName: fromName,
	}
}

// GetEmailConfigForUser loads SMTP settings from the DeveloperSettings
// record belonging to the given user (store owner). The stored password is
// decrypted before being returned. This is used for store-specific emails
// such as email marketing campaigns, notifications, and quotations.
func GetEmailConfigForUser(userID uuid.UUID) (EmailConfig, error) {
	var settings models.DeveloperSettings
	if err := DB.Where("user_id = ?", userID).First(&settings).Error; err != nil {
		return EmailConfig{}, fmt.Errorf("developer settings not found for user: %w", err)
	}

	port := settings.SMTPPort
	if port == 0 {
		port = 587
	}

	password := ""
	if settings.EncryptedSMTPPassword != "" {
		decrypted, err := Decrypt(settings.EncryptedSMTPPassword)
		if err != nil {
			return EmailConfig{}, fmt.Errorf("failed to decrypt SMTP password: %w", err)
		}
		password = decrypted
	}

	fromName := settings.FromName
	if fromName == "" {
		fromName = "TruERP"
	}

	return EmailConfig{
		Host:     strings.TrimSpace(settings.SMTPHost),
		Port:     port,
		Username: strings.TrimSpace(settings.SMTPUsername),
		Password: password,
		From:     strings.TrimSpace(settings.FromEmail),
		FromName: fromName,
	}, nil
}

// EmailConfiguredForUser reports whether the given user has SMTP settings
// configured in DeveloperSettings.
func EmailConfiguredForUser(userID uuid.UUID) bool {
	cfg, err := GetEmailConfigForUser(userID)
	if err != nil {
		return false
	}
	return cfg.Host != "" && cfg.From != ""
}

// SendEmailForUser sends an email using the SMTP credentials configured in
// the given user's DeveloperSettings. Returns an error if SMTP is not
// configured for the user or the send fails.
func SendEmailForUser(userID uuid.UUID, to, subject, body string) error {
	cfg, err := GetEmailConfigForUser(userID)
	if err != nil {
		return err
	}
	if cfg.Host == "" || cfg.From == "" {
		return fmt.Errorf("SMTP not configured for user in developer settings")
	}
	return SendEmailWithConfig(cfg, to, subject, body)
}

func EmailConfigured() bool {
	cfg := GetEmailConfig()
	return cfg.Host != "" && cfg.From != ""
}

func FrontendURL() string {
	url := strings.TrimSpace(os.Getenv("FRONTEND_URL"))
	if url == "" {
		return "http://localhost:3000"
	}
	return strings.TrimRight(url, "/")
}

func SendEmail(to, subject, body string) error {
	cfg := GetEmailConfig()
	if !EmailConfigured() {
		return fmt.Errorf("email not configured")
	}
	return SendEmailWithConfig(cfg, to, subject, body)
}

func SendEmailWithConfig(cfg EmailConfig, to, subject, body string) error {
	if cfg.Host == "" || cfg.From == "" {
		return fmt.Errorf("email not configured")
	}
	if cfg.Port == 0 {
		cfg.Port = 587
	}

	from := cfg.From
	if cfg.FromName != "" {
		from = fmt.Sprintf("%s <%s>", cfg.FromName, cfg.From)
	}

	msg := strings.Join([]string{
		fmt.Sprintf("From: %s", from),
		fmt.Sprintf("To: %s", to),
		fmt.Sprintf("Subject: %s", subject),
		"MIME-Version: 1.0",
		"Content-Type: text/html; charset=UTF-8",
		"",
		body,
	}, "\r\n")

	client, err := dialSMTPClient(cfg)
	if err != nil {
		return err
	}
	defer client.Close()

	if cfg.Username != "" {
		auth := smtp.PlainAuth("", cfg.Username, cfg.Password, cfg.Host)
		if err = client.Auth(auth); err != nil {
			return fmt.Errorf("SMTP authentication failed: %w", err)
		}
	}

	if err = client.Mail(cfg.From); err != nil {
		return fmt.Errorf("SMTP MAIL FROM failed: %w", err)
	}
	if err = client.Rcpt(to); err != nil {
		return fmt.Errorf("SMTP RCPT TO failed: %w", err)
	}

	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("SMTP DATA failed: %w", err)
	}
	if _, err = w.Write([]byte(msg)); err != nil {
		return fmt.Errorf("SMTP write failed: %w", err)
	}
	if err = w.Close(); err != nil {
		return fmt.Errorf("SMTP message close failed: %w", err)
	}

	return client.Quit()
}

// dialSMTPConn opens a TCP connection to the SMTP server.
// Port 465 uses implicit TLS (SMTPS); other ports use plain TCP and STARTTLS when available.
func dialSMTPConn(cfg EmailConfig) (net.Conn, error) {
	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	// Bounded dial + whole-session deadline: an unreachable/firewalled SMTP
	// host must fail fast with a real error instead of outliving the reverse
	// proxy's 60s timeout (which surfaces in the browser as a CORS failure).
	dialer := &net.Dialer{Timeout: smtpDialTimeout}
	var (
		conn net.Conn
		err  error
	)
	if cfg.Port == 465 {
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{ServerName: cfg.Host})
		if err != nil {
			return nil, fmt.Errorf("failed to connect to SMTP server %s (TLS): %w", addr, err)
		}
	} else {
		conn, err = dialer.Dial("tcp", addr)
		if err != nil {
			return nil, fmt.Errorf("failed to connect to SMTP server %s: %w", addr, err)
		}
	}
	_ = conn.SetDeadline(time.Now().Add(smtpSessionTimeout))
	return conn, nil
}

const (
	smtpDialTimeout    = 15 * time.Second
	smtpSessionTimeout = 45 * time.Second
)

func dialSMTPClient(cfg EmailConfig) (*smtp.Client, error) {
	if cfg.Host == "" {
		return nil, fmt.Errorf("SMTP host is required")
	}
	if cfg.Port == 0 {
		cfg.Port = 587
	}

	conn, err := dialSMTPConn(cfg)
	if err != nil {
		return nil, err
	}

	client, err := smtp.NewClient(conn, cfg.Host)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("failed to create SMTP client: %w", err)
	}

	// Port 465 is already TLS-wrapped; other ports upgrade via STARTTLS when supported.
	if cfg.Port != 465 {
		if ok, _ := client.Extension("STARTTLS"); ok {
			tlsConfig := &tls.Config{ServerName: cfg.Host}
			if err = client.StartTLS(tlsConfig); err != nil {
				client.Close()
				return nil, fmt.Errorf("STARTTLS failed: %w", err)
			}
		}
	}

	return client, nil
}

func TestSMTPConnection(cfg EmailConfig) error {
	if cfg.Port == 0 {
		cfg.Port = 587
	}

	client, err := dialSMTPClient(cfg)
	if err != nil {
		return err
	}
	defer client.Close()

	if cfg.Username != "" {
		auth := smtp.PlainAuth("", cfg.Username, cfg.Password, cfg.Host)
		if err = client.Auth(auth); err != nil {
			return fmt.Errorf("SMTP authentication failed: %w", err)
		}
	}

	return nil
}

func SendPasswordResetOTPEmail(to, otp string) error {
	subject := "Your TruERP password reset code"
	body := fmt.Sprintf(`<p>Hello,</p>
<p>We received a request to reset your TruERP account password.</p>
<p>Your verification code is: <strong style="font-size:24px;letter-spacing:4px;">%s</strong></p>
<p>This code expires in 15 minutes. If you did not request a password reset, you can ignore this email.</p>
<p>— TruERP by Gooseroot</p>`, otp)

	if err := SendEmail(to, subject, body); err != nil {
		return err
	}
	return nil
}

func LogPasswordResetOTP(email, otp string) {
	log.Printf("[password-reset] email=%s otp=%s (SMTP not configured — use this code for testing)", email, otp)
}

// PDFAttachment describes a single PDF file to attach to an email.
type PDFAttachment struct {
	Filename string
	Content  []byte
}

// SendEmailWithPDFAttachmentForUser sends an HTML email with one or more PDF
// attachments using the SMTP credentials configured in the given user's
// DeveloperSettings. The message is encoded as multipart/mixed with a
// text/html body part followed by base64-encoded PDF attachment parts.
func SendEmailWithPDFAttachmentForUser(userID uuid.UUID, to, subject, body string, attachments []PDFAttachment) error {
	cfg, err := GetEmailConfigForUser(userID)
	if err != nil {
		return err
	}
	if cfg.Host == "" || cfg.From == "" {
		return fmt.Errorf("SMTP not configured for user in developer settings")
	}
	return SendEmailWithPDFAttachmentAndConfig(cfg, to, subject, body, attachments)
}

// SendEmailWithPDFAttachmentAndConfig sends an HTML email with PDF attachments
// using the provided EmailConfig.
func SendEmailWithPDFAttachmentAndConfig(cfg EmailConfig, to, subject, body string, attachments []PDFAttachment) error {
	if cfg.Host == "" || cfg.From == "" {
		return fmt.Errorf("email not configured")
	}
	if cfg.Port == 0 {
		cfg.Port = 587
	}

	from := cfg.From
	if cfg.FromName != "" {
		from = fmt.Sprintf("%s <%s>", cfg.FromName, cfg.From)
	}

	boundary := "truerp_boundary_" + strings.ReplaceAll(uuid.New().String(), "-", "")

	var msg strings.Builder
	msg.WriteString(fmt.Sprintf("From: %s\r\n", from))
	msg.WriteString(fmt.Sprintf("To: %s\r\n", to))
	msg.WriteString(fmt.Sprintf("Subject: %s\r\n", subject))
	msg.WriteString("MIME-Version: 1.0\r\n")
	msg.WriteString(fmt.Sprintf("Content-Type: multipart/mixed; boundary=\"%s\"\r\n", boundary))
	msg.WriteString("\r\n")

	// HTML body part
	msg.WriteString(fmt.Sprintf("--%s\r\n", boundary))
	msg.WriteString("Content-Type: text/html; charset=UTF-8\r\n")
	msg.WriteString("Content-Transfer-Encoding: 8bit\r\n")
	msg.WriteString("\r\n")
	msg.WriteString(body)
	msg.WriteString("\r\n")

	// Attachment parts
	for _, att := range attachments {
		if len(att.Content) == 0 {
			continue
		}
		msg.WriteString(fmt.Sprintf("--%s\r\n", boundary))
		msg.WriteString(fmt.Sprintf("Content-Type: application/pdf; name=\"%s\"\r\n", att.Filename))
		msg.WriteString("Content-Transfer-Encoding: base64\r\n")
		msg.WriteString(fmt.Sprintf("Content-Disposition: attachment; filename=\"%s\"\r\n", att.Filename))
		msg.WriteString("\r\n")

		encoded := base64.StdEncoding.EncodeToString(att.Content)
		// Wrap base64 at 76 characters per RFC 2045.
		for i := 0; i < len(encoded); i += 76 {
			end := i + 76
			if end > len(encoded) {
				end = len(encoded)
			}
			msg.WriteString(encoded[i:end])
			msg.WriteString("\r\n")
		}
	}

	msg.WriteString(fmt.Sprintf("--%s--\r\n", boundary))

	client, err := dialSMTPClient(cfg)
	if err != nil {
		return err
	}
	defer client.Close()

	if cfg.Username != "" {
		auth := smtp.PlainAuth("", cfg.Username, cfg.Password, cfg.Host)
		if err = client.Auth(auth); err != nil {
			return fmt.Errorf("SMTP authentication failed: %w", err)
		}
	}

	if err = client.Mail(cfg.From); err != nil {
		return fmt.Errorf("SMTP MAIL FROM failed: %w", err)
	}
	if err = client.Rcpt(to); err != nil {
		return fmt.Errorf("SMTP RCPT TO failed: %w", err)
	}

	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("SMTP DATA failed: %w", err)
	}
	if _, err = w.Write([]byte(msg.String())); err != nil {
		return fmt.Errorf("SMTP write failed: %w", err)
	}
	if err = w.Close(); err != nil {
		return fmt.Errorf("SMTP message close failed: %w", err)
	}

	return client.Quit()
}
