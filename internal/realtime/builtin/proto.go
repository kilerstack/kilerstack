package builtin

import (
	"encoding/json"
	"errors"
	"fmt"
)

// Phoenix channel wire format as realtime-js uses it.
//
//	vsn 1.0.0  text frame, JSON object {topic, event, payload, ref, join_ref}
//	vsn 2.0.0  text frame, JSON array [join_ref, ref, topic, event, payload]
//	           binary frame kind 3 (user broadcast push, client to server)
//	           binary frame kind 4 (user broadcast, server to client)

// Serializer versions.
const (
	vsn1 = 1 // "1.0.0"
	vsn2 = 2 // "2.0.0"
)

// Phoenix events.
const (
	evJoin    = "phx_join"
	evLeave   = "phx_leave"
	evReply   = "phx_reply"
	evClose   = "phx_close"
	evError   = "phx_error"
	evHeart   = "heartbeat"
	evAccess  = "access_token"
	evBcast   = "broadcast"
	evPres    = "presence"
	evPresSt  = "presence_state"
	evPresDif = "presence_diff"
	evSystem  = "system"
	evPG      = "postgres_changes"
)

// Binary frame kinds of the vsn 2 broadcast format.
const (
	kindUserBroadcastPush = 3
	kindUserBroadcast     = 4
)

// Payload encodings inside a binary broadcast frame.
const (
	encBinary = 0
	encJSON   = 1
)

// inMsg is one decoded client message.
type inMsg struct {
	JoinRef string
	Ref     string
	Topic   string
	Event   string
	Payload json.RawMessage // JSON text; empty for a binary broadcast

	// Set for a binary user broadcast (vsn 2, kind 3).
	Binary     bool
	BinEvent   string
	BinMeta    json.RawMessage
	BinPayload []byte // raw bytes (encoding 0) or JSON text (encoding 1)
	BinEnc     int
}

// parseText decodes a text frame.
func parseText(vsn int, b []byte) (*inMsg, error) {
	if vsn == vsn1 {
		var o struct {
			Topic   string          `json:"topic"`
			Event   string          `json:"event"`
			Payload json.RawMessage `json:"payload"`
			Ref     *string         `json:"ref"`
			JoinRef *string         `json:"join_ref"`
		}
		if err := json.Unmarshal(b, &o); err != nil {
			return nil, err
		}
		m := &inMsg{Topic: o.Topic, Event: o.Event, Payload: o.Payload}
		if o.Ref != nil {
			m.Ref = *o.Ref
		}
		if o.JoinRef != nil {
			m.JoinRef = *o.JoinRef
		}
		return m, nil
	}
	var a []json.RawMessage
	if err := json.Unmarshal(b, &a); err != nil {
		return nil, err
	}
	if len(a) != 5 {
		return nil, fmt.Errorf("expected 5 elements, got %d", len(a))
	}
	m := &inMsg{Payload: a[4]}
	var jr, r *string
	if err := json.Unmarshal(a[0], &jr); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(a[1], &r); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(a[2], &m.Topic); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(a[3], &m.Event); err != nil {
		return nil, err
	}
	if jr != nil {
		m.JoinRef = *jr
	}
	if r != nil {
		m.Ref = *r
	}
	return m, nil
}

// parseBinary decodes a client binary frame (kind 3, user broadcast push).
//
//	[3, joinRefLen, refLen, topicLen, eventLen, metaLen, enc, joinRef, ref, topic, event, meta, payload]
func parseBinary(b []byte) (*inMsg, error) {
	if len(b) < 7 || b[0] != kindUserBroadcastPush {
		return nil, errors.New("unknown binary frame")
	}
	jl, rl, tl, el, ml, enc := int(b[1]), int(b[2]), int(b[3]), int(b[4]), int(b[5]), int(b[6])
	off := 7
	if len(b) < off+jl+rl+tl+el+ml {
		return nil, errors.New("short binary frame")
	}
	take := func(n int) []byte {
		s := b[off : off+n]
		off += n
		return s
	}
	m := &inMsg{Binary: true, BinEnc: enc, Event: evBcast}
	m.JoinRef = string(take(jl))
	m.Ref = string(take(rl))
	m.Topic = string(take(tl))
	m.BinEvent = string(take(el))
	if ml > 0 {
		m.BinMeta = append(json.RawMessage(nil), take(ml)...)
	}
	m.BinPayload = b[off:]
	return m, nil
}

// outMsg is one message to a client, kept in a form that both serializers can encode.
type outMsg struct {
	JoinRef string // empty = null
	Ref     string // empty = null
	Topic   string
	Event   string
	Payload []byte // JSON text
}

// frame is an encoded message for the write queue.
type frame struct {
	binary bool
	data   []byte
}

// encodeText encodes m as a text frame for the given serializer.
func encodeText(vsn int, m *outMsg) []byte {
	topic, _ := json.Marshal(m.Topic)
	event, _ := json.Marshal(m.Event)
	payload := m.Payload
	if len(payload) == 0 {
		payload = []byte("null")
	}
	jr, r := []byte("null"), []byte("null")
	if m.JoinRef != "" {
		jr, _ = json.Marshal(m.JoinRef)
	}
	if m.Ref != "" {
		r, _ = json.Marshal(m.Ref)
	}
	var b []byte
	if vsn == vsn1 {
		b = make([]byte, 0, len(payload)+len(topic)+len(event)+64)
		b = append(b, `{"topic":`...)
		b = append(b, topic...)
		b = append(b, `,"event":`...)
		b = append(b, event...)
		b = append(b, `,"payload":`...)
		b = append(b, payload...)
		b = append(b, `,"ref":`...)
		b = append(b, r...)
		// The Phoenix V1 serializer has no join_ref field.
		b = append(b, '}')
		return b
	}
	b = make([]byte, 0, len(payload)+len(topic)+len(event)+32)
	b = append(b, '[')
	b = append(b, jr...)
	b = append(b, ',')
	b = append(b, r...)
	b = append(b, ',')
	b = append(b, topic...)
	b = append(b, ',')
	b = append(b, event...)
	b = append(b, ',')
	b = append(b, payload...)
	b = append(b, ']')
	return b
}

// encodeUserBroadcast builds the vsn 2 binary frame (kind 4):
//
//	[4, topicLen, eventLen, metaLen, enc, topic, event, meta, payload]
//
// It returns nil when a field is longer than 255 bytes.
func encodeUserBroadcast(topic, event string, meta []byte, enc int, payload []byte) []byte {
	if len(topic) > 255 || len(event) > 255 || len(meta) > 255 {
		return nil
	}
	b := make([]byte, 0, 5+len(topic)+len(event)+len(meta)+len(payload))
	b = append(b, kindUserBroadcast, byte(len(topic)), byte(len(event)), byte(len(meta)), byte(enc))
	b = append(b, topic...)
	b = append(b, event...)
	b = append(b, meta...)
	b = append(b, payload...)
	return b
}

// reply builds a phx_reply message.
func reply(joinRef, ref, topic, status string, response any) *outMsg {
	resp := []byte("{}")
	if response != nil {
		if raw, ok := response.([]byte); ok {
			resp = raw
		} else if b, err := json.Marshal(response); err == nil {
			resp = b
		}
	}
	st, _ := json.Marshal(status)
	p := make([]byte, 0, len(resp)+32)
	p = append(p, `{"status":`...)
	p = append(p, st...)
	p = append(p, `,"response":`...)
	p = append(p, resp...)
	p = append(p, '}')
	return &outMsg{JoinRef: joinRef, Ref: ref, Topic: topic, Event: evReply, Payload: p}
}

// push builds a server push (no ref).
func push(joinRef, topic, event string, payload any) *outMsg {
	b, _ := json.Marshal(payload)
	return &outMsg{JoinRef: joinRef, Topic: topic, Event: event, Payload: b}
}
