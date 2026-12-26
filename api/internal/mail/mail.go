// Package mail delivers transactional email: login codes, invitations and
// warnings about lapsed cloud data.
package mail

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net"
	"net/smtp"
	"net/textproto"
	"strings"
	"time"
)

// ErrNotConfigured means there is no mail server, so nothing was sent.
var ErrNotConfigured = errors.New("SMTP is not configured")

// ErrUncertain means the connection broke while the server was accepting the
// message: it may or may not arrive.
var ErrUncertain = errors.New("the email may or may not have been sent")

// Sender delivers login codes over SMTP, or logs them when SMTP is unconfigured.
type Sender struct {
	host string
	addr string
	auth smtp.Auth
	from string
	log  *slog.Logger
}

// Config configures the SMTP Sender.
type Config struct {
	Host     string
	Port     int
	Username string
	Password string
	From     string
}

// New builds a Sender. With an empty Host it runs in log-only (dev) mode.
func New(c Config, log *slog.Logger) *Sender {
	s := &Sender{from: c.From, log: log}
	if c.Host != "" {
		s.host = c.Host
		s.addr = fmt.Sprintf("%s:%d", c.Host, c.Port)
		s.auth = smtp.PlainAuth("", c.Username, c.Password, c.Host)
	}
	return s
}

// SendOTP emails (or logs) a one-time login code.
func (s *Sender) SendOTP(ctx context.Context, to, code string) error {
	if s.host == "" {
		s.log.Warn("SMTP not configured; logging OTP for dev only", "email", to, "code", code)
		return nil
	}
	subject := "Arib POS login code"
	body := fmt.Sprintf("Your Arib POS login code is: %s\r\n\r\nIt expires shortly. If you did not request it, ignore this email.", code)
	msg := strings.Join([]string{
		"From: " + s.from,
		"To: " + to,
		"Subject: " + subject,
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=UTF-8",
		"",
		body,
	}, "\r\n")
	return smtp.SendMail(s.addr, s.auth, extractAddr(s.from), []string{to}, []byte(msg))
}

// SendInvite emails (or logs) a tenant invitation. There is no accept token
// or link (spec-console-rbac D6) — OTP sign-in with this address is the
// accept step — so the message only needs to name the tenant and say how to
// get in.
func (s *Sender) SendInvite(ctx context.Context, to, tenantName string) error {
	if s.host == "" {
		s.log.Warn("SMTP not configured; logging invite for dev only", "email", to, "tenant", tenantName)
		return nil
	}
	subject := fmt.Sprintf("You've been invited to %s on Arib POS", tenantName)
	body := fmt.Sprintf(
		"You've been invited to join %s on Arib POS.\r\n\r\n"+
			"Sign in with this email address (%s): open the app and enter it to receive a one-time login code.",
		tenantName, to)
	msg := strings.Join([]string{
		"From: " + s.from,
		"To: " + to,
		"Subject: " + subject,
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=UTF-8",
		"",
		body,
	}, "\r\n")
	return smtp.SendMail(s.addr, s.auth, extractAddr(s.from), []string{to}, []byte(msg))
}

func extractAddr(from string) string {
	if i := strings.LastIndex(from, "<"); i >= 0 {
		return strings.TrimSuffix(from[i+1:], ">")
	}
	return from
}

// SendCloudDataWarning tells an owner how long the central copy of their data is
// still kept. Unlike the emails above it fails without SMTP, because the caller
// records whether the owner was warned.
func (s *Sender) SendCloudDataWarning(ctx context.Context, to, tenantName string, stoppedAt, keptUntil time.Time, daysLeft int) error {
	if s.host == "" {
		return ErrNotConfigured
	}
	left := "7 أيام"
	if daysLeft == 1 {
		left = "يوم واحد"
	}
	body := fmt.Sprintf(`مرحبًا،

توقفت مزامنة «%s» في %s لانتهاء الاشتراك.

نحتفظ بنسخة بياناتك على خوادمنا حتى %s، أي بقي %s. بعد هذا التاريخ قد نحذفها نهائيًا.

بياناتك على أجهزتك لا تتأثر، والبرنامج يستمر في العمل كالمعتاد.

للاحتفاظ بالنسخة ومتابعة المزامنة، جدّد اشتراك المزامنة من صفحة الفوترة في لوحة التحكم أو تواصل معنا قبل هذا التاريخ. وإذا جدّدت بعد الحذف، فستحتاج إلى إعادة مزامنة كاملة من كل فرع.

AribONE
`, tenantName, arabicDate(stoppedAt), arabicDate(keptUntil), left)
	return s.deliver(ctx, to, "بقي "+left+" على انتهاء حفظ بيانات المزامنة", body)
}

// deliver sends a message in any language and tells a message that was refused
// from one that may have been sent.
func (s *Sender) deliver(ctx context.Context, to, subject, body string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	conn, err := new(net.Dialer).DialContext(ctx, "tcp", s.addr)
	if err != nil {
		return err
	}
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	c, err := smtp.NewClient(conn, s.host)
	if err != nil {
		_ = conn.Close()
		return err
	}
	defer c.Close()
	if ok, _ := c.Extension("STARTTLS"); ok {
		if err := c.StartTLS(&tls.Config{ServerName: s.host}); err != nil {
			return err
		}
	}
	if ok, _ := c.Extension("AUTH"); ok {
		if err := c.Auth(s.auth); err != nil {
			return err
		}
	}
	if err := c.Mail(extractAddr(s.from)); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(compose(s.from, to, subject, body)); err != nil {
		return err // without its end the server drops the message
	}
	if err := w.Close(); err != nil {
		if errors.As(err, new(*textproto.Error)) {
			return err // refused
		}
		return fmt.Errorf("%w: %w", ErrUncertain, err)
	}
	_ = c.Quit() // the server has the message
	return nil
}

func compose(from, to, subject, body string) []byte {
	encoded := base64.StdEncoding.EncodeToString([]byte(body))
	var lines strings.Builder
	for len(encoded) > 76 {
		lines.WriteString(encoded[:76] + "\r\n")
		encoded = encoded[76:]
	}
	lines.WriteString(encoded)
	return []byte(strings.Join([]string{
		"From: " + from,
		"To: " + to,
		"Subject: " + mime.BEncoding.Encode("UTF-8", subject),
		"Date: " + time.Now().Format(time.RFC1123Z),
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=UTF-8",
		"Content-Transfer-Encoding: base64",
		"",
		lines.String(),
		"",
	}, "\r\n"))
}

var arabicMonths = [...]string{"يناير", "فبراير", "مارس", "أبريل", "مايو", "يونيو", "يوليو", "أغسطس", "سبتمبر", "أكتوبر", "نوفمبر", "ديسمبر"}

// arabicDate is the day in Egypt, as "5 يناير 2027".
func arabicDate(t time.Time) string {
	if cairo, err := time.LoadLocation("Africa/Cairo"); err == nil {
		t = t.In(cairo)
	}
	return fmt.Sprintf("%d %s %d", t.Day(), arabicMonths[t.Month()-1], t.Year())
}
