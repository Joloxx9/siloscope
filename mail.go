package main

import (
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"os"
	"strconv"
	"strings"
	"time"
)

// mailer sends plain-text email through an SMTP server. Silo does not expose
// its own SMTP password, so Siloscope takes its own SMTP_* settings.
type mailer struct {
	host     string
	port     int
	username string
	password string
	from     mail.Address
}

func mailerFromEnvironment() (*mailer, error) {
	host := strings.TrimSpace(os.Getenv("SMTP_HOST"))
	if host == "" {
		return nil, nil
	}
	port := 587
	if raw := strings.TrimSpace(os.Getenv("SMTP_PORT")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > 65535 {
			return nil, errors.New("SMTP_PORT must be a port number")
		}
		port = value
	}
	from, err := mail.ParseAddress(strings.TrimSpace(os.Getenv("SMTP_FROM")))
	if err != nil {
		return nil, errors.New("SMTP_FROM must be an email address, optionally with a name: Silo <silo@example.com>")
	}
	return &mailer{
		host:     host,
		port:     port,
		username: strings.TrimSpace(os.Getenv("SMTP_USERNAME")),
		password: os.Getenv("SMTP_PASSWORD"),
		from:     *from,
	}, nil
}

// send delivers one message to one recipient. Port 465 uses implicit TLS;
// other ports require STARTTLS before authenticating.
func (m *mailer) send(to, subject, body string) error {
	recipient, err := mail.ParseAddress(to)
	if err != nil {
		return errors.New("invalid recipient address")
	}
	address := net.JoinHostPort(m.host, strconv.Itoa(m.port))
	tlsConfig := &tls.Config{ServerName: m.host, MinVersion: tls.VersionTLS12}
	dialer := &net.Dialer{Timeout: 15 * time.Second}
	var conn net.Conn
	if m.port == 465 {
		conn, err = tls.DialWithDialer(dialer, "tcp", address, tlsConfig)
	} else {
		conn, err = dialer.Dial("tcp", address)
	}
	if err != nil {
		return fmt.Errorf("connect to SMTP server: %w", err)
	}
	_ = conn.SetDeadline(time.Now().Add(60 * time.Second))
	client, err := smtp.NewClient(conn, m.host)
	if err != nil {
		conn.Close()
		return fmt.Errorf("SMTP greeting: %w", err)
	}
	defer client.Close()
	if m.port != 465 {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return errors.New("SMTP server does not offer STARTTLS")
		}
		if err := client.StartTLS(tlsConfig); err != nil {
			return fmt.Errorf("STARTTLS: %w", err)
		}
	}
	if m.username != "" {
		if err := client.Auth(smtp.PlainAuth("", m.username, m.password, m.host)); err != nil {
			return fmt.Errorf("SMTP login: %w", err)
		}
	}
	if err := client.Mail(m.from.Address); err != nil {
		return fmt.Errorf("SMTP sender rejected: %w", err)
	}
	if err := client.Rcpt(recipient.Address); err != nil {
		return fmt.Errorf("SMTP recipient rejected: %w", err)
	}
	writer, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := writer.Write(buildMessage(m.from, *recipient, subject, body)); err != nil {
		return err
	}
	if err := writer.Close(); err != nil {
		return fmt.Errorf("SMTP server refused the message: %w", err)
	}
	return client.Quit()
}

func buildMessage(from, to mail.Address, subject, body string) []byte {
	var builder strings.Builder
	header := func(name, value string) { builder.WriteString(name + ": " + value + "\r\n") }
	header("From", from.String())
	header("To", to.String())
	header("Subject", mime.QEncoding.Encode("utf-8", strings.NewReplacer("\r", " ", "\n", " ").Replace(subject)))
	header("Date", time.Now().Format(time.RFC1123Z))
	header("Message-ID", fmt.Sprintf("<siloscope.%d@%s>", time.Now().UnixNano(), messageIDDomain(from.Address)))
	header("MIME-Version", "1.0")
	header("Content-Type", "text/plain; charset=utf-8")
	header("Content-Transfer-Encoding", "8bit")
	builder.WriteString("\r\n")
	// smtp.Client.Data dot-stuffs lines itself.
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		builder.WriteString(line + "\r\n")
	}
	return []byte(builder.String())
}

func messageIDDomain(address string) string {
	if _, domain, ok := strings.Cut(address, "@"); ok && domain != "" {
		return domain
	}
	return "siloscope.local"
}
