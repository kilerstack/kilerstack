package panel

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

type rtUser struct {
	ID    string `json:"id"`
	Email string `json:"email"`
}

type rtInspectorData struct {
	Ref     string
	Channel string
	Role    string
	Users   []rtUser
	Running bool
	WSPath  string // path of the WebSocket on this origin
}

func (p *Panel) rtIndex(c *Ctx) {
	c.Redirect("/projects/" + pathEsc(c.Proj.Ref) + "/realtime/inspector")
}

func (p *Panel) rtInspectorPage(c *Ctx) {
	v := c.newView("Realtime Inspector", "realtime")
	v.Crumb = "Inspector"
	d := &rtInspectorData{Ref: c.Proj.Ref, Channel: c.Q("channel"), Role: c.Q("role"), WSPath: "/p/" + pathEsc(c.Proj.Ref) + "/realtime/v1/websocket"}
	if d.Channel == "" {
		d.Channel = "room-1"
	}
	if d.Role != "anon" && d.Role != "authenticated" {
		d.Role = "postgres"
	}
	var st struct {
		Running bool `json:"running"`
	}
	_ = c.realtimeStat(&st)
	d.Running = st.Running
	var out struct {
		Users []rtUser `json:"users"`
	}
	if c.get(c.api("auth/users?per_page=50"), &out) == nil {
		d.Users = out.Users
	}
	v.Data = d
	c.Render("realtime_inspector", v)
}

// rtToken hands the browser a key for the role it wants to play. The browser keeps it in memory only.
func (p *Panel) rtToken(c *Ctx) {
	var in struct {
		Role   string `json:"role"`
		UserID string `json:"user_id"`
	}
	b, _ := io.ReadAll(io.LimitReader(c.R.Body, 4096))
	_ = json.Unmarshal(b, &in)
	in.Role, in.UserID = strings.TrimSpace(in.Role), strings.TrimSpace(in.UserID)
	res := c.call(http.MethodPost, c.api("realtime/token"), map[string]any{"role": in.Role, "user_id": in.UserID})
	c.W.Header().Set("Content-Type", "application/json")
	c.W.Header().Set("Cache-Control", "no-store")
	c.W.WriteHeader(res.Status)
	_, _ = c.W.Write(res.Body)
}
