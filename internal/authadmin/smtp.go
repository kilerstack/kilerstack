package authadmin

import (
	"crypto/tls"
	"fmt"
	"github.com/kilerstack/kilerstack/internal/config"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/kilerstack/kilerstack/internal/admin"
	"github.com/kilerstack/kilerstack/internal/names"
	"github.com/kilerstack/kilerstack/internal/project"
)

// SMTPResult is the reply of POST auth/smtp/test.
type SMTPResult struct {
	OK       bool   `json:"ok"`
	MS       int64  `json:"ms"`
	Response string `json:"response,omitempty"` // last server reply, for example "250 2.0.0 OK"
	Error    string `json:"error,omitempty"`
	Step     string `json:"step,omitempty"` // where it failed: connect, starttls, auth, sender, recipient, data
}

// smtpTest sends one e-mail with the saved SMTP settings of the project.
// The result is always 200 with ok true or false, so the panel can show the
// server's own words (for example "535 5.7.8 authentication failed").
func (x *api) smtpTest(w http.ResponseWriter, r *http.Request, p *project.Project) {
	var b struct {
		To string `json:"to"`
	}
	if !admin.ReadJSON(w, r, &b) {
		return
	}
	if !emailRe.MatchString(b.To) {
		admin.WriteError(w, http.StatusUnprocessableEntity, "Enter a valid e-mail address.")
		return
	}
	env, err := x.a.Manager.ProjectEnv(r.Context(), p.Ref, project.ScopeAuth)
	if err != nil {
		admin.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	env = config.WithSMTPDefault(env) // the shared mail server counts as SMTP
	host := env["GOTRUE_SMTP_HOST"]
	if strings.EqualFold(strings.TrimSpace(host), "host.docker.internal") {
		// The auth container reaches the host by this name; the test runs on the host itself.
		host = "127.0.0.1"
	}
	if host == "" {
		admin.WriteError(w, http.StatusUnprocessableEntity, "SMTP is not configured")
		return
	}
	port, _ := strconv.Atoi(env["GOTRUE_SMTP_PORT"])
	if port == 0 {
		port = 587
	}
	res := SendTestMail(host, port, env["GOTRUE_SMTP_USER"], env["GOTRUE_SMTP_PASS"],
		env["GOTRUE_SMTP_ADMIN_EMAIL"], env["GOTRUE_SMTP_SENDER_NAME"], b.To, p.Name)
	admin.WriteJSON(w, http.StatusOK, res)
}

// SendTestMail connects to an SMTP server and sends one short message.
// Port 465 uses TLS at once; other ports use STARTTLS when the server offers it.
func SendTestMail(host string, port int, user, pass, from, fromName, to, projectName string) *SMTPResult {
	body := "This is a test e-mail from kilerstack.\r\nProject: " + strings.NewReplacer("\r", " ", "\n", " ").Replace(projectName) +
		"\r\nIf you can read this, the SMTP settings work.\r\n"
	return SendMail(host, port, user, pass, from, fromName, to, "kilerstack SMTP test", body)
}

// SendMail sends one plain text message (the same connection rules as SendTestMail).
// body uses \r\n line ends; a line with a single dot is escaped by the DATA writer.
func SendMail(host string, port int, user, pass, from, fromName, to, subject, body string) *SMTPResult {
	t0 := time.Now()
	res := &SMTPResult{}
	fail := func(step string, err error) *SMTPResult {
		res.Step, res.Error, res.MS = step, err.Error(), time.Since(t0).Milliseconds()
		return res
	}
	if from == "" {
		return fail("sender", fmt.Errorf("sender e-mail is empty"))
	}
	// Resolve once and connect to that address: a second lookup could answer differently (DNS rebinding).
	ip, err := resolveSMTPTarget(host, allowPrivateSMTP())
	if err != nil {
		return fail("connect", err)
	}
	addr := net.JoinHostPort(ip.String(), strconv.Itoa(port))
	d := net.Dialer{Timeout: 15 * time.Second}
	var conn net.Conn
	if port == 465 {
		conn, err = tls.DialWithDialer(&d, "tcp", addr, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
	} else {
		conn, err = d.Dial("tcp", addr)
	}
	if err != nil {
		return fail("connect", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		// Whatever answered is not an SMTP server. Do not repeat its words: they can be internal data.
		return fail("connect", fmt.Errorf("the server did not answer like an SMTP server (no 220 greeting)"))
	}
	defer c.Close()
	if port != 465 {
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}); err != nil {
				return fail("starttls", err)
			}
		}
	}
	if user != "" {
		if ok, _ := c.Extension("AUTH"); !ok {
			return fail("auth", fmt.Errorf("the server does not offer AUTH on this connection"))
		}
		if err := c.Auth(smtp.PlainAuth("", user, pass, host)); err != nil {
			return fail("auth", err)
		}
	}
	if err := c.Mail(from); err != nil {
		return fail("sender", err)
	}
	if err := c.Rcpt(to); err != nil {
		return fail("recipient", err)
	}
	id, err := c.Text.Cmd("DATA")
	if err != nil {
		return fail("data", err)
	}
	c.Text.StartResponse(id)
	if _, _, err := c.Text.ReadResponse(354); err != nil {
		c.Text.EndResponse(id)
		return fail("data", err)
	}
	c.Text.EndResponse(id)
	name := strings.NewReplacer("\r", "", "\n", "", `"`, "").Replace(fromName)
	subject = strings.NewReplacer("\r", " ", "\n", " ").Replace(subject)
	hdr := "From: " + quoteAddr(name, from) + "\r\nTo: " + to + "\r\nSubject: " + subject + "\r\n" +
		"Date: " + time.Now().Format(time.RFC1123Z) + "\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n"
	dw := c.Text.DotWriter()
	if _, err := dw.Write([]byte(hdr + body)); err != nil {
		return fail("data", err)
	}
	if err := dw.Close(); err != nil {
		return fail("data", err)
	}
	code, msg, err := c.Text.ReadResponse(250)
	if err != nil {
		return fail("data", err)
	}
	_ = c.Quit()
	res.OK, res.MS = true, time.Since(t0).Milliseconds()
	res.Response = fmt.Sprintf("%d %s", code, strings.TrimSpace(msg))
	return res
}

// allowPrivateSMTP says whether the test mail may go to a loopback or private address.
// A local development instance may (a mail catcher on 127.0.0.1 is normal there). A production
// instance may not, unless KILERSTACK_SMTP_ALLOW_PRIVATE=1 says so.
func allowPrivateSMTP() bool {
	switch strings.ToLower(strings.TrimSpace(names.Getenv("KILERSTACK_SMTP_ALLOW_PRIVATE"))) {
	case "1", "true", "yes":
		return true
	case "0", "false", "no":
		return false
	}
	switch strings.ToLower(strings.TrimSpace(names.Getenv("KILERSTACK_ENV"))) {
	case "production", "prod":
		return false
	case "local", "dev", "development":
		return true
	}
	if u, err := url.Parse(names.Getenv("KILERSTACK_PUBLIC_URL")); err == nil && u.Scheme == "https" {
		return false
	}
	return true
}

var cgnat = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

// smtpBlocked explains why an address is never a mail server for this panel, or "".
// Loopback and private ranges count only when allowPrivate is false.
func smtpBlocked(ip net.IP, allowPrivate bool) string {
	switch {
	case ip.IsUnspecified():
		return "an unspecified address"
	case ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast():
		return "a link-local address"
	case ip.IsMulticast():
		return "a multicast address"
	case cgnat.Contains(ip):
		return "a carrier-grade NAT address"
	case !allowPrivate && ip.IsLoopback():
		return "a loopback address"
	case !allowPrivate && ip.IsPrivate():
		return "a private network address"
	}
	return ""
}

// resolveSMTPTarget returns the one address to connect to.
func resolveSMTPTarget(host string, allowPrivate bool) (net.IP, error) {
	var ips []net.IP
	if ip := net.ParseIP(host); ip != nil {
		ips = []net.IP{ip}
	} else {
		var err error
		if ips, err = net.LookupIP(host); err != nil || len(ips) == 0 {
			return nil, fmt.Errorf("the host name %q does not resolve", host)
		}
	}
	var why string
	for _, ip := range ips {
		if w := smtpBlocked(ip, allowPrivate); w != "" {
			why = w + " (" + ip.String() + ")"
			continue
		}
		return ip, nil
	}
	return nil, fmt.Errorf("refusing to connect to %s", why)
}

func quoteAddr(name, addr string) string {
	if name == "" {
		return addr
	}
	return `"` + name + `" <` + addr + `>`
}
