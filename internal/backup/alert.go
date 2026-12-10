package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/authadmin"
	"github.com/kilerstack/kilerstack/internal/names"
)

// Alerts. A failed nightly run (a project, the meta DB, or an upload) must not
// stay a single log line. Set one or both:
//
//	KILERSTACK_ALERT_WEBHOOK_URL  POST {"text": ..., "content": ...}: Slack and Discord webhooks read one of them
//	KILERSTACK_ALERT_EMAIL        an address; sent through the shared mail server (KILERSTACK_SMTP_*)
//
// GET /healthz/backup answers 503 when backups are late, for an external uptime check.

// alertWebhookURL and alertEmail return the settings ("" when not set).
func alertWebhookURL() string { return strings.TrimSpace(names.Getenv("KILERSTACK_ALERT_WEBHOOK_URL")) }
func alertEmail() string      { return strings.TrimSpace(names.Getenv("KILERSTACK_ALERT_EMAIL")) }

// AlertsOn reports whether any alert channel is set.
func AlertsOn() bool { return alertWebhookURL() != "" || alertEmail() != "" }

// alert sends one message to every channel that is set. It logs and does not
// return errors: a broken alert channel must not stop the backups.
func (s *Service) alert(ctx context.Context, subject string, lines []string) {
	subject = "[kilerstack " + s.a.Cfg.Instance + "] " + subject
	text := subject + "\n" + strings.Join(lines, "\n")
	if u := alertWebhookURL(); u != "" {
		if err := postWebhook(ctx, u, text); err != nil {
			s.a.Log.Error("backup alert webhook failed", "err", err)
		}
	}
	if to := alertEmail(); to != "" {
		if err := sendAlertMail(to, subject, text); err != nil {
			s.a.Log.Error("backup alert e-mail failed", "err", err)
		}
	}
	if !AlertsOn() {
		s.a.Log.Warn("backup problem and no alert channel set (KILERSTACK_ALERT_WEBHOOK_URL, KILERSTACK_ALERT_EMAIL)", "subject", subject)
	}
}

func postWebhook(ctx context.Context, url, text string) error {
	body, _ := json.Marshal(map[string]string{"text": text, "content": truncate(text, 1900)})
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("webhook answered %d", resp.StatusCode)
	}
	return nil
}

func sendAlertMail(to, subject, text string) error {
	host := strings.TrimSpace(names.Getenv("KILERSTACK_SMTP_HOST"))
	from := strings.TrimSpace(names.Getenv("KILERSTACK_SMTP_ADMIN_EMAIL"))
	if host == "" || from == "" {
		return fmt.Errorf("KILERSTACK_ALERT_EMAIL needs KILERSTACK_SMTP_HOST and KILERSTACK_SMTP_ADMIN_EMAIL")
	}
	port := 587
	if n, err := strconv.Atoi(strings.TrimSpace(names.Getenv("KILERSTACK_SMTP_PORT"))); err == nil && n > 0 {
		port = n
	}
	body := strings.ReplaceAll(text, "\n", "\r\n") + "\r\n"
	res := authadmin.SendMail(host, port, names.Getenv("KILERSTACK_SMTP_USER"), names.Getenv("KILERSTACK_SMTP_PASS"),
		from, "kilerstack", to, subject, body)
	if !res.OK {
		return fmt.Errorf("%s: %s", res.Step, res.Error)
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
