package builtin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// HTTP broadcast: realtime-js sends a message without a socket through
//
//	POST /api/broadcast                          {"messages":[{topic, event, payload, private}]}
//	POST /api/broadcast/<topic>/events/<event>   JSON or binary body, ?private=true&persist=true
//
// Both answer 202 with no body.

const maxBroadcastBody = 4 << 20

// ServeBroadcast handles the two broadcast endpoints. rest is the path after
// "/api/broadcast" ("" or "/<topic>/events/<event>").
func (s *Server) ServeBroadcast(w http.ResponseWriter, r *http.Request, ref, rest string) {
	t := s.Tenant(ref)
	if t == nil {
		jsonErr(w, http.StatusServiceUnavailable, "Realtime is not ready for this project")
		return
	}
	if r.Method != http.MethodPost {
		jsonErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	tok := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if tok == "" {
		tok = r.Header.Get("apikey")
	}
	if tok == "" {
		tok = r.URL.Query().Get("apikey")
	}
	cl, aerr := verifyJWT(tok, t.config().JWTSecret, time.Now())
	if aerr != nil {
		jsonErr(w, http.StatusUnauthorized, aerr.Reason)
		return
	}
	if !t.events.allow(t.config().Limits.MaxEventsPerSecond) {
		jsonErr(w, http.StatusTooManyRequests, "Too many messages per second")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBroadcastBody))
	if err != nil {
		jsonErr(w, http.StatusRequestEntityTooLarge, "payload too large")
		return
	}
	type msg struct {
		Topic   string
		Event   string
		Payload []byte
		Enc     int
		Private bool
		Persist bool
	}
	var msgs []msg
	if rest == "" {
		var in struct {
			Messages []struct {
				Topic   string          `json:"topic"`
				Event   string          `json:"event"`
				Payload json.RawMessage `json:"payload"`
				Private bool            `json:"private"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(body, &in); err != nil || len(in.Messages) == 0 {
			jsonErr(w, http.StatusUnprocessableEntity, "messages must be a non-empty list")
			return
		}
		for _, m := range in.Messages {
			if m.Topic == "" || m.Event == "" {
				jsonErr(w, http.StatusUnprocessableEntity, "every message needs topic and event")
				return
			}
			p := []byte(m.Payload)
			if len(p) == 0 {
				p = []byte("{}")
			}
			msgs = append(msgs, msg{Topic: m.Topic, Event: m.Event, Payload: p, Enc: encJSON, Private: m.Private})
		}
	} else {
		parts := strings.Split(strings.TrimPrefix(rest, "/"), "/")
		if len(parts) != 3 || parts[1] != "events" || parts[0] == "" || parts[2] == "" {
			jsonErr(w, http.StatusNotFound, "Not found")
			return
		}
		q := r.URL.Query()
		m := msg{Topic: unescape(parts[0]), Event: unescape(parts[2]), Private: q.Get("private") == "true", Enc: encJSON, Payload: body}
		m.Persist = q.Get("persist") == "true" || q.Has("persist[ttl]")
		if strings.HasPrefix(r.Header.Get("Content-Type"), "application/octet-stream") {
			m.Enc = encBinary
		} else if !json.Valid(body) {
			jsonErr(w, http.StatusUnprocessableEntity, "body must be JSON")
			return
		}
		if m.Persist && !m.Private {
			jsonErr(w, http.StatusUnprocessableEntity, "a public channel cannot store a message")
			return
		}
		msgs = append(msgs, m)
	}
	// Private topics need write rights: the policies on realtime.messages decide.
	// The batch endpoint answers 202 and drops the messages without rights, like the
	// Elixir server. The one-message endpoint (new in builtin mode) says 403.
	allowed := map[string]bool{}
	kept := msgs[:0]
	for _, m := range msgs {
		if !m.Private {
			kept = append(kept, m)
			continue
		}
		ok, seen := allowed[m.Topic]
		if !seen {
			pol, err := t.authorize(r.Context(), cl, m.Topic)
			if err != nil {
				jsonErr(w, http.StatusInternalServerError, "could not check the channel policies")
				return
			}
			ok = pol.bcastWrite
			allowed[m.Topic] = ok
		}
		if ok {
			kept = append(kept, m)
		} else if rest != "" {
			jsonErr(w, http.StatusForbidden, "Unauthorized: You do not have permissions to write to this Channel topic: "+m.Topic)
			return
		}
	}
	msgs = kept
	for _, m := range msgs {
		if m.Persist && m.Enc == encJSON {
			// Stored messages go through the database: the NOTIFY from the
			// insert delivers them, and they stay in realtime.messages.
			if err := t.sendViaDB(r.Context(), m.Topic, m.Event, m.Payload); err != nil {
				jsonErr(w, http.StatusInternalServerError, "could not store the message")
				return
			}
			continue
		}
		t.deliver(m.Topic, m.Private, &bcast{topic: "realtime:" + m.Topic, event: m.Event, payload: m.Payload, enc: m.Enc})
	}
	w.WriteHeader(http.StatusAccepted)
}

// deliver fans a message out to the channels of a topic.
func (t *Tenant) deliver(name string, private bool, b *bcast) {
	if tp := t.topic(topicKey("realtime:"+name, private), false); tp != nil {
		tp.fanout(b, nil)
	}
}

// sendViaDB stores a private message with realtime.send.
func (t *Tenant) sendViaDB(ctx context.Context, topic, event string, payload []byte) error {
	pool, err := t.db.get(ctx)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := t.db.ensurePartitions(ctx); err != nil {
		return err
	}
	_, err = pool.Exec(ctx, `select realtime.send($1::jsonb, $2, $3, true)`, string(payload), event, topic)
	return err
}

func unescape(s string) string {
	if u, err := url.PathUnescape(s); err == nil {
		return u
	}
	return s
}

func jsonErr(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	b, _ := json.Marshal(map[string]string{"message": msg})
	_, _ = w.Write(b)
}

// replayMessages reads stored broadcasts of a private topic (oldest first).
func (t *Tenant) replayMessages(ctx context.Context, topic string, sinceMs int64, limit int) ([]*bcast, error) {
	if limit <= 0 || limit > 25 {
		limit = 25
	}
	pool, err := t.db.get(ctx)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rows, err := pool.Query(ctx, `select id::text, event, payload::text, binary_payload from (
			select id, event, payload, binary_payload, inserted_at from realtime.messages
			where topic = $1 and extension = 'broadcast' and private = true
			  and inserted_at >= (to_timestamp($2::double precision / 1000.0) at time zone 'utc')
			  and (expires_at is null or expires_at > (now() at time zone 'utc'))
			order by inserted_at desc limit $3) r order by inserted_at asc`, topic, sinceMs, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*bcast
	for rows.Next() {
		var id string
		var ev, js *string
		var bin []byte
		if err := rows.Scan(&id, &ev, &js, &bin); err != nil {
			return nil, err
		}
		b := &bcast{topic: "realtime:" + topic, enc: encJSON}
		if ev != nil {
			b.event = *ev
		}
		switch {
		case bin != nil:
			b.enc, b.payload = encBinary, bin
		case js != nil:
			b.payload = []byte(*js)
		default:
			b.payload = []byte("null")
		}
		b.meta, _ = json.Marshal(map[string]any{"id": id, "replayed": true})
		out = append(out, b)
	}
	return out, rows.Err()
}
