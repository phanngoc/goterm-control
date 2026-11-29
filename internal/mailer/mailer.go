// Package mailer sends the few emails accounts need: an invite, a password
// reset. Plain SMTP with STARTTLS (or implicit TLS on 465); nothing queued —
// a failed send is reported to the caller, who still has the link to hand
// over some other way.
package mailer

import (
	"crypto/tls"
	"fmt"
	"mime"
	"net"
	"net/smtp"
	"strings"
	"time"
)

// Config is where mail goes out.
type Config struct {
	Host     string
	Port     int // 587 (STARTTLS) by default; 465 = implicit TLS
	Username string
	Password string
	From     string // "BomClaw <bot@example.org>"
}

// Mailer sends messages. A nil *Mailer is valid and sends nothing.
type Mailer struct {
	cfg  Config
	send func(addr string, a smtp.Auth, from string, to []string, msg []byte) error // tests
}

// New returns a mailer, or nil when no host is configured.
func New(cfg Config) *Mailer {
	if strings.TrimSpace(cfg.Host) == "" {
		return nil
	}
	if cfg.Port == 0 {
		cfg.Port = 587
	}
	if cfg.From == "" {
		cfg.From = cfg.Username
	}
	return &Mailer{cfg: cfg}
}

// Enabled reports whether mail can be sent.
func (m *Mailer) Enabled() bool { return m != nil }

// Message is one plain-text email.
type Message struct {
	To      string
	Subject string
	Body    string
}

// Build renders the RFC 5322 bytes of a message.
func (m *Mailer) Build(msg Message) ([]byte, error) {
	if strings.ContainsAny(msg.To, "\r\n") || strings.ContainsAny(msg.Subject, "\r\n") {
		return nil, fmt.Errorf("mailer: header injection refused")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "From: %s\r\n", m.cfg.From)
	fmt.Fprintf(&b, "To: %s\r\n", msg.To)
	fmt.Fprintf(&b, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", msg.Subject))
	fmt.Fprintf(&b, "Date: %s\r\n", time.Now().Format(time.RFC1123Z))
	b.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n")
	b.WriteString(strings.ReplaceAll(msg.Body, "\n", "\r\n"))
	return []byte(b.String()), nil
}

// Send delivers one message.
func (m *Mailer) Send(msg Message) error {
	if m == nil {
		return fmt.Errorf("mailer: no SMTP server configured")
	}
	raw, err := m.Build(msg)
	if err != nil {
		return err
	}
	from := m.cfg.From
	if i := strings.LastIndex(from, "<"); i >= 0 {
		from = strings.Trim(from[i:], "<> ")
	}
	addr := net.JoinHostPort(m.cfg.Host, fmt.Sprint(m.cfg.Port))
	var auth smtp.Auth
	if m.cfg.Username != "" {
		auth = smtp.PlainAuth("", m.cfg.Username, m.cfg.Password, m.cfg.Host)
	}
	if m.send != nil {
		return m.send(addr, auth, from, []string{msg.To}, raw)
	}
	if m.cfg.Port == 465 {
		return sendImplicitTLS(addr, m.cfg.Host, auth, from, msg.To, raw)
	}
	return smtp.SendMail(addr, auth, from, []string{msg.To}, raw) // STARTTLS when offered
}

func sendImplicitTLS(addr, host string, auth smtp.Auth, from, to string, raw []byte) error {
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 15 * time.Second}, "tcp", addr, &tls.Config{ServerName: host})
	if err != nil {
		return err
	}
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	defer c.Close()
	if auth != nil {
		if err := c.Auth(auth); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(raw); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// NewWithSender is New with the network replaced — for tests elsewhere.
func NewWithSender(cfg Config, send func(addr string, a smtp.Auth, from string, to []string, msg []byte) error) *Mailer {
	m := New(cfg)
	if m != nil {
		m.send = send
	}
	return m
}
