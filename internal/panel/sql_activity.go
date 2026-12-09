package panel

// "View running queries": pg_stat_activity of the project database, with
// counters, a filter and a confirmed cancel or terminate.

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/kilerstack/kilerstack/internal/dbadmin"
)

type sqlSessView struct {
	PID       int32
	User      string
	App       string
	State     string // label
	Kind      string // badge kind
	Query     string
	Dur       string
	Wait      string
	BlockedBy string
	Idle      bool
}

type sqlActView struct {
	Ref      string
	Err      string
	Conns    string
	Active   int
	IdleTx   int
	Blocked  int
	Top      string
	Longest  string
	Sessions []sqlSessView
	Total    int
	State    string
	Q        string
	PollURL  string
}

func fmtDur(sec float64) string {
	s := int(sec)
	switch {
	case s < 1:
		return "<1s"
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm %ds", s/60, s%60)
	}
	return fmt.Sprintf("%dh %dm", s/3600, s%3600/60)
}

func stateLabel(s string) (string, string) {
	switch s {
	case "active":
		return "ACTIVE", "ok"
	case "idle":
		return "IDLE", ""
	case "idle in transaction":
		return "IDLE IN TX", "warn"
	case "idle in transaction (aborted)":
		return "IDLE IN TX (ABORTED)", "danger"
	case "":
		return "-", ""
	}
	return strings.ToUpper(s), ""
}

func (c *Ctx) activityView() *sqlActView {
	v := &sqlActView{Ref: c.Proj.Ref, State: c.Q("state"), Q: strings.TrimSpace(c.Q("q"))}
	v.PollURL = "/projects/" + pathEsc(c.Proj.Ref) + "/sql/_activity?state=" + url.QueryEscape(v.State) + "&q=" + url.QueryEscape(v.Q)
	var out struct {
		Sessions []dbadmin.Session     `json:"sessions"`
		Stats    dbadmin.ActivityStats `json:"stats"`
	}
	res := c.call(http.MethodGet, c.api("sql/activity"), nil)
	if !res.OK() || res.JSON(&out) != nil {
		v.Err = res.Message()
		if v.Err == "" {
			v.Err = "The activity list did not load."
		}
		v.Conns, v.Top, v.Longest = "-", "-", "-"
		return v
	}
	st := out.Stats
	v.Conns = strconv.Itoa(st.Connections) + " / " + strconv.Itoa(st.MaxConnections)
	v.Active, v.IdleTx, v.Blocked = st.Active, st.IdleInTx, st.Blocked
	v.Top, v.Longest = "-", "-"
	if st.TopBlocker > 0 {
		v.Top = "PID " + strconv.Itoa(int(st.TopBlocker))
	}
	if st.Active > 0 {
		v.Longest = fmtDur(st.Longest)
	}
	v.Total = len(out.Sessions)
	q := strings.ToLower(v.Q)
	for _, s := range out.Sessions {
		if v.State != "" && s.State != v.State {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(s.Query+" "+s.User+" "+s.Application), q) {
			continue
		}
		label, kind := stateLabel(s.State)
		sv := sqlSessView{PID: s.PID, User: s.User, App: s.Application, State: label, Kind: kind, Dur: fmtDur(s.Seconds), Idle: s.State != "active"}
		sv.Query = cut(strings.Join(strings.Fields(s.Query), " "), 140)
		if s.Wait != "" {
			sv.Wait = s.WaitType + ": " + s.Wait
		}
		if len(s.BlockedBy) > 0 {
			ids := make([]string, len(s.BlockedBy))
			for i, b := range s.BlockedBy {
				ids[i] = strconv.Itoa(int(b))
			}
			sv.BlockedBy = "PID " + strings.Join(ids, ", ")
		}
		v.Sessions = append(v.Sessions, sv)
	}
	return v
}

func (p *Panel) sqlActivityPage(c *Ctx) {
	v, d := p.sqlView(c, "activity")
	d.Bar = c.sqlBar("activity", 0)
	d.Act = c.activityView()
	c.Render("sql", v)
}

func (p *Panel) sqlActivityFrag(c *Ctx) {
	c.Frag("sql", "sql-activity", c.activityView())
}

func (p *Panel) sqlSessionDialog(c *Ctx) {
	pid, _ := strconv.Atoi(c.Q("pid"))
	term := c.Q("act") == "terminate"
	title, body, btn := "Cancel the query of session "+strconv.Itoa(pid)+"?",
		"The running query stops with an error. The session stays open, so the application that owns it can go on.", "Cancel query"
	if term {
		title, body, btn = "Terminate session "+strconv.Itoa(pid)+"?",
			"The database closes the connection. A transaction that is open in it rolls back. The application that owns the session has to reconnect.", "Terminate session"
	}
	c.Frag("sql", "confirm-dialog", map[string]any{
		"ID": "sqlsess", "Title": title, "Body": body, "Button": btn, "Danger": true,
		"Action": "/projects/" + pathEsc(c.Proj.Ref) + "/sql/activity/cancel",
		"Fields": map[string]string{"pid": strconv.Itoa(pid), "terminate": map[bool]string{true: "1", false: ""}[term]},
	})
}

func (p *Panel) sqlSessionCancel(c *Ctx) {
	pid, _ := strconv.Atoi(c.F("pid"))
	res := c.call(http.MethodPost, c.api("sql/activity/cancel"), map[string]any{"pid": pid, "terminate": c.F("terminate") == "1"})
	c.Trigger("closeModal", "")
	if !res.OK() {
		c.Toast(res.Message(), true)
	} else if c.F("terminate") == "1" {
		c.Toast("Session "+strconv.Itoa(pid)+" terminated", false)
	} else {
		c.Toast("Cancel sent to session "+strconv.Itoa(pid), false)
	}
	c.Frag("sql", "sql-activity-oob", c.activityView())
}
