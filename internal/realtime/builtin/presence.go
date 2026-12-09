package builtin

import (
	"encoding/json"
	"sort"
)

// presMeta is one tracked presence entry (what Phoenix calls a meta).
type presMeta struct {
	key  string
	ref  string
	json []byte // {"phx_ref": ..., "phx_ref_prev": ..., ...payload}
	ch   *Channel
}

// buildMeta merges the tracked payload with the Phoenix presence fields.
func buildMeta(ref, prev string, payload json.RawMessage) []byte {
	m := map[string]json.RawMessage{}
	_ = json.Unmarshal(payload, &m) // a payload that is not an object tracks as {}
	if m == nil {
		m = map[string]json.RawMessage{}
	}
	r, _ := json.Marshal(ref)
	m["phx_ref"] = r
	if prev != "" {
		p, _ := json.Marshal(prev)
		m["phx_ref_prev"] = p
	}
	b, _ := json.Marshal(m)
	return b
}

// presenceStateJSON is the presence_state payload: {key: {metas: [...]}}.
// The caller holds tp.mu.
func (tp *topic) presenceStateJSON() []byte {
	keys := make([]string, 0, len(tp.pres))
	for k, v := range tp.pres {
		if len(v) > 0 {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	b := []byte{'{'}
	for i, k := range keys {
		if i > 0 {
			b = append(b, ',')
		}
		kb, _ := json.Marshal(k)
		b = append(b, kb...)
		b = append(b, `:{"metas":[`...)
		for j, m := range tp.pres[k] {
			if j > 0 {
				b = append(b, ',')
			}
			b = append(b, m.json...)
		}
		b = append(b, `]}`...)
	}
	return append(b, '}')
}

// diffJSON builds a presence_diff payload.
func diffJSON(joins, leaves []*presMeta) []byte {
	part := func(list []*presMeta) []byte {
		b := []byte{'{'}
		// group by key, keep order of first appearance
		seen := map[string]bool{}
		first := true
		for _, m := range list {
			if seen[m.key] {
				continue
			}
			seen[m.key] = true
			if !first {
				b = append(b, ',')
			}
			first = false
			kb, _ := json.Marshal(m.key)
			b = append(b, kb...)
			b = append(b, `:{"metas":[`...)
			n := 0
			for _, x := range list {
				if x.key != m.key {
					continue
				}
				if n > 0 {
					b = append(b, ',')
				}
				n++
				b = append(b, x.json...)
			}
			b = append(b, `]}`...)
		}
		return append(b, '}')
	}
	out := []byte(`{"joins":`)
	out = append(out, part(joins)...)
	out = append(out, `,"leaves":`...)
	out = append(out, part(leaves)...)
	return append(out, '}')
}

// pushDiff sends a presence_diff to every member that listens to presence.
// The caller holds tp.mu, so diffs keep their order.
func (tp *topic) pushDiff(joins, leaves []*presMeta) {
	payload := diffJSON(joins, leaves)
	var f1, f2 []byte
	for ch := range tp.mem {
		if !ch.presenceEnabled || !ch.policies().presRead || !ch.isJoined() {
			continue
		}
		m := &outMsg{Topic: ch.topic, Event: evPresDif, Payload: payload}
		if ch.c.vsn == vsn1 {
			if f1 == nil {
				f1 = encodeText(vsn1, m)
			}
			ch.c.enqueue(frame{data: f1})
		} else {
			if f2 == nil {
				f2 = encodeText(vsn2, m)
			}
			ch.c.enqueue(frame{data: f2})
		}
	}
}

// onPresence handles the "presence" event: track and untrack.
func (ch *Channel) onPresence(m *inMsg) {
	var p struct {
		Event   string          `json:"event"`
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(m.Payload, &p); err != nil {
		if m.Ref != "" {
			ch.c.send(reply(ch.joinRef, m.Ref, ch.topic, "error", nil))
		}
		return
	}
	if !ch.t.events.allow(ch.t.config().Limits.MaxEventsPerSecond) {
		ch.c.send(&outMsg{JoinRef: ch.joinRef, Topic: ch.topic, Event: evSystem, Payload: sysMessage("Too many messages per second", "error", "system", ch.name)})
		if m.Ref != "" {
			ch.c.send(reply(ch.joinRef, m.Ref, ch.topic, "error", nil))
		}
		return
	}
	tp := ch.tpp.Load()
	switch p.Event {
	case "track":
		if ch.private && !ch.policies().presWrite {
			if m.Ref != "" {
				ch.c.send(reply(ch.joinRef, m.Ref, ch.topic, "error", nil))
			}
			return
		}
		tp.mu.Lock()
		if ch.state.Load() != stJoined {
			tp.mu.Unlock()
			return
		}
		if m.Ref != "" {
			ch.c.send(reply(ch.joinRef, m.Ref, ch.topic, "ok", nil))
		}
		ref := randID(12)
		old := ch.tracked
		prev := ""
		if old != nil {
			prev = old.ref
		}
		nm := &presMeta{key: ch.presenceKey, ref: ref, json: buildMeta(ref, prev, p.Payload), ch: ch}
		var leaves []*presMeta
		if old != nil {
			tp.removeMeta(old)
			leaves = []*presMeta{old}
		}
		tp.pres[nm.key] = append(tp.pres[nm.key], nm)
		ch.tracked = nm
		tp.pushDiff([]*presMeta{nm}, leaves)
		tp.mu.Unlock()
	case "untrack":
		tp.mu.Lock()
		if m.Ref != "" {
			ch.c.send(reply(ch.joinRef, m.Ref, ch.topic, "ok", nil))
		}
		if old := ch.tracked; old != nil {
			ch.tracked = nil
			tp.removeMeta(old)
			tp.pushDiff(nil, []*presMeta{old})
		}
		tp.mu.Unlock()
	default:
		if m.Ref != "" {
			ch.c.send(reply(ch.joinRef, m.Ref, ch.topic, "error", nil))
		}
	}
}

// removeMeta deletes a meta from the topic state. The caller holds tp.mu.
func (tp *topic) removeMeta(old *presMeta) {
	list := tp.pres[old.key]
	for i, x := range list {
		if x == old {
			list = append(list[:i:i], list[i+1:]...)
			break
		}
	}
	if len(list) == 0 {
		delete(tp.pres, old.key)
	} else {
		tp.pres[old.key] = list
	}
}

// untrackLocked removes the channel's presence when it leaves. It takes tp.mu itself.
func (ch *Channel) untrackLocked() {
	tp := ch.tpp.Load()
	if tp == nil {
		return
	}
	tp.mu.Lock()
	defer tp.mu.Unlock()
	if old := ch.tracked; old != nil {
		ch.tracked = nil
		tp.removeMeta(old)
		// The leaving channel is no longer a member, so it gets no diff.
		delete(tp.mem, ch)
		tp.pushDiff(nil, []*presMeta{old})
	}
}
