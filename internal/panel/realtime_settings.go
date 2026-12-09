package panel

import (
	"net/http"
	"strconv"
)

type rtSettingVals struct {
	MaxConcurrentUsers   int  `json:"max_concurrent_users"`
	MaxEventsPerSecond   int  `json:"max_events_per_second"`
	MaxJoinsPerSecond    int  `json:"max_joins_per_second"`
	MaxChannelsPerClient int  `json:"max_channels_per_client"`
	PrivateOnly          bool `json:"private_only"`
	PresenceEnabled      bool `json:"presence_enabled"`
}

type rtSlot struct {
	Name       string `json:"name"`
	Active     bool   `json:"active"`
	WalStatus  string `json:"wal_status"`
	RetainedKB int64  `json:"retained_kb"`
}

type rtSettingsData struct {
	Ref        string
	S          rtSettingVals
	Defaults   rtSettingVals
	Over       map[string]any
	Running    bool
	Registered bool
	Builtin    bool // the Go server inside kilerstack runs Realtime (no container)
	Image      string
	Memory     string
	Tenants    int
	Sockets    int
	Channels   int
	Slots      []rtSlot
	Card       string // card that answers with a result
	Err        string
	Saved      bool
}

func (p *Panel) rtLoadSettings(c *Ctx, d *rtSettingsData) *Banner {
	var out struct {
		Settings   rtSettingVals  `json:"settings"`
		Defaults   rtSettingVals  `json:"defaults"`
		Overrides  map[string]any `json:"overrides"`
		Running    bool           `json:"running"`
		Registered bool           `json:"registered"`
	}
	bn := c.get(c.api("realtime/settings"), &out)
	if bn != nil {
		bn.Title = "Could not read the Realtime settings."
		return bn
	}
	d.S, d.Defaults, d.Over, d.Running, d.Registered = out.Settings, out.Defaults, out.Overrides, out.Running, out.Registered
	var st struct {
		Mode     string   `json:"mode"`
		Image    string   `json:"image"`
		Memory   string   `json:"memory"`
		Tenants  int      `json:"tenants"`
		Sockets  int      `json:"sockets"`
		Channels int      `json:"channels"`
		Slots    []rtSlot `json:"slots"`
	}
	if c.realtimeStat(&st) == nil {
		d.Builtin = st.Mode == "builtin"
		d.Image, d.Memory, d.Tenants, d.Slots = st.Image, st.Memory, st.Tenants, st.Slots
		d.Sockets, d.Channels = st.Sockets, st.Channels
	}
	return nil
}

func (p *Panel) rtSettingsPage(c *Ctx) {
	v := c.newView("Realtime Settings", "realtime")
	v.Crumb = "Settings"
	d := &rtSettingsData{Ref: c.Proj.Ref}
	v.Banner = p.rtLoadSettings(c, d)
	v.Data = d
	c.Render("realtime_settings", v)
}

// rtSettingsSave saves one card. An empty number removes the override (back to the default).
func (p *Panel) rtSettingsSave(c *Ctx) {
	rtStatForget()
	card := c.F("_card")
	body := map[string]any{}
	d := &rtSettingsData{Ref: c.Proj.Ref, Card: card}
	switch card {
	case "access":
		body["private_only"] = c.F("public_access") != "1"
		body["presence_enabled"] = c.F("presence") == "1"
	case "limits":
		for _, k := range []string{"max_concurrent_users", "max_events_per_second", "max_joins_per_second", "max_channels_per_client"} {
			s := c.F(k)
			if s == "" {
				body[k] = nil
				continue
			}
			n, err := strconv.Atoi(s)
			if err != nil {
				_ = p.rtLoadSettings(c, d)
				d.Err = "Enter whole numbers only."
				c.FragStatus(http.StatusUnprocessableEntity, "#rt-"+card, "outerHTML", "realtime_settings", "rt-card-"+card, d)
				return
			}
			body[k] = n
		}
	default:
		c.W.WriteHeader(http.StatusBadRequest)
		return
	}
	res := c.call(http.MethodPut, c.api("realtime/settings"), body)
	bn := p.rtLoadSettings(c, d)
	if !res.OK() {
		d.Err = res.Message()
		c.FragStatus(http.StatusUnprocessableEntity, "#rt-"+card, "outerHTML", "realtime_settings", "rt-card-"+card, d)
		return
	}
	if bn != nil {
		d.Err = bn.Detail
	}
	d.Saved = true
	c.Toast("Realtime settings saved.", false)
	c.Frag("realtime_settings", "rt-card-"+card, d)
}
