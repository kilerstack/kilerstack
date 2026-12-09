package builtin

import (
	"encoding/json"
)

// bcast is one broadcast message on its way to the members of a topic.
type bcast struct {
	topic   string // realtime:<name>
	event   string
	payload []byte // JSON text (enc JSON) or raw bytes
	enc     int
	meta    []byte // JSON object or nil
}

// textPayload builds the JSON payload of a "broadcast" push:
// {"event":..,"meta":..,"payload":..,"type":"broadcast"}.
func (b *bcast) textPayload() []byte {
	ev, _ := json.Marshal(b.event)
	out := make([]byte, 0, len(b.payload)+len(ev)+48)
	out = append(out, `{"event":`...)
	out = append(out, ev...)
	if len(b.meta) > 0 {
		out = append(out, `,"meta":`...)
		out = append(out, b.meta...)
	}
	out = append(out, `,"payload":`...)
	out = append(out, b.payload...)
	out = append(out, `,"type":"broadcast"}`...)
	return out
}

// fanout sends the message to every member of the topic. from is the sending
// channel (nil for messages from the database or the HTTP API); it only gets
// its own message back when it joined with broadcast.self.
func (tp *topic) fanout(b *bcast, from *Channel) {
	var v1, v2 *frame
	built1, built2 := false, false
	tp.mu.RLock()
	defer tp.mu.RUnlock()
	for ch := range tp.mem {
		if from != nil && ch == from && !ch.self {
			continue
		}
		if !ch.isJoined() {
			continue
		}
		if ch.private && !ch.policies().bcastRead {
			continue
		}
		if ch.c.vsn == vsn1 {
			if !built1 {
				built1 = true
				if b.enc == encJSON {
					f := frame{data: encodeText(vsn1, &outMsg{Topic: b.topic, Event: evBcast, Payload: b.textPayload()})}
					v1 = &f
				}
			}
			if v1 != nil {
				ch.c.enqueue(*v1)
			}
			continue
		}
		if !built2 {
			built2 = true
			if bin := encodeUserBroadcast(b.topic, b.event, b.meta, b.enc, b.payload); bin != nil {
				v2 = &frame{binary: true, data: bin}
			} else if b.enc == encJSON {
				v2 = &frame{data: encodeText(vsn2, &outMsg{Topic: b.topic, Event: evBcast, Payload: b.textPayload()})}
			}
		}
		if v2 != nil {
			ch.c.enqueue(*v2)
		}
	}
}
