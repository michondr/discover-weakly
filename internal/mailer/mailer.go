// Package mailer sends the "new Discover Weekly archived" notification over SMTP.
package mailer

import (
	"fmt"
	"net/smtp"
	"strings"
)

// Mailer holds SMTP connection details.
type Mailer struct {
	host     string
	port     string
	user     string
	password string
	from     string
	to       string
}

// New builds a Mailer.
func New(host, port, user, password, from, to string) *Mailer {
	return &Mailer{host: host, port: port, user: user, password: password, from: from, to: to}
}

// NewPlaylistData is the content for the notification email.
type NewPlaylistData struct {
	WeekLabel    string // e.g. "2026-06-15"
	NewURL       string // this week's archived playlist
	PrevURL      string // last week's archived playlist (may be empty)
	TrackCount   int
}

// SendNewPlaylist sends the notification. It is a no-op-safe HTML email.
func (m *Mailer) SendNewPlaylist(d NewPlaylistData) error {
	subject := fmt.Sprintf("🎧 Your Discover Weekly was refreshed — archived as %s", d.WeekLabel)

	var prevBlock string
	if d.PrevURL != "" {
		prevBlock = fmt.Sprintf(
			`<p>Before they vanish, here's <strong>last week's</strong> Discover Weekly, safely archived:</p>
<p><a href="%s">▶ Listen to last week's picks</a></p>`, d.PrevURL)
	} else {
		prevBlock = `<p>This is the first archive — no previous week to link to yet. Next Monday you'll get a link to this one.</p>`
	}

	html := fmt.Sprintf(`<!DOCTYPE html>
<html><body style="font-family:-apple-system,Segoe UI,Roboto,Helvetica,Arial,sans-serif;line-height:1.5;color:#222">
<h2>Spotify just refreshed your Discover Weekly 🎶</h2>
<p>A fresh batch of songs landed in your Discover Weekly. I've archived this week's set as
<strong>%s</strong> (%d tracks) so it won't disappear.</p>
%s
<p style="margin-top:24px"><a href="%s">▶ Open this week's archive (%s)</a></p>
<hr style="border:none;border-top:1px solid #eee;margin:24px 0">
<p style="font-size:12px;color:#888">Sent automatically by your Discover Weekly Sync container.</p>
</body></html>`, d.WeekLabel, d.TrackCount, prevBlock, d.NewURL, d.WeekLabel)

	return m.send(subject, html)
}

func (m *Mailer) send(subject, htmlBody string) error {
	var msg strings.Builder
	fmt.Fprintf(&msg, "From: %s\r\n", m.from)
	fmt.Fprintf(&msg, "To: %s\r\n", m.to)
	fmt.Fprintf(&msg, "Subject: %s\r\n", subject)
	msg.WriteString("MIME-Version: 1.0\r\n")
	msg.WriteString("Content-Type: text/html; charset=\"UTF-8\"\r\n")
	msg.WriteString("\r\n")
	msg.WriteString(htmlBody)

	addr := m.host + ":" + m.port
	recipients := splitAndTrim(m.to)

	// Use auth only when credentials are present (some relays are open on the LAN).
	var auth smtp.Auth
	if m.user != "" {
		auth = smtp.PlainAuth("", m.user, m.password, m.host)
	}

	if err := smtp.SendMail(addr, auth, m.from, recipients, []byte(msg.String())); err != nil {
		return fmt.Errorf("send mail via %s: %w", addr, err)
	}
	return nil
}

func splitAndTrim(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
