package builtin

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// msgListener delivers broadcasts that start in the database
// (realtime.send, realtime.broadcast_changes, inserts into realtime.messages).
// A trigger sends NOTIFY at commit; the listener fans the message out to the
// channels of the topic.
type msgListener struct {
	t      *Tenant
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	ready  chan struct{} // closed after the first LISTEN
	once   sync.Once
}

func newMsgListener(t *Tenant) *msgListener {
	ctx, cancel := context.WithCancel(context.Background())
	return &msgListener{t: t, ctx: ctx, cancel: cancel, done: make(chan struct{}), ready: make(chan struct{})}
}

func (l *msgListener) start() { go l.run() }

func (l *msgListener) stop() {
	l.cancel()
	select {
	case <-l.done:
	case <-time.After(5 * time.Second):
	}
}

func (l *msgListener) run() {
	defer close(l.done)
	delay := time.Duration(0)
	for l.ctx.Err() == nil {
		err := l.session()
		if l.ctx.Err() != nil {
			return
		}
		l.t.log().Warn("realtime: message listener lost", "err", err)
		if delay == 0 {
			delay = 500 * time.Millisecond
		} else if delay < 10*time.Second {
			delay *= 2
		}
		select {
		case <-time.After(delay):
		case <-l.ctx.Done():
			return
		}
	}
}

// session listens until the connection fails.
func (l *msgListener) session() error {
	ctx, cancel := context.WithTimeout(l.ctx, 30*time.Second)
	conn, err := l.t.connect(ctx, "kilerstack-realtime-listen")
	cancel()
	if err != nil {
		if conn != nil {
			conn.Close(context.Background())
		}
		return err
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(l.ctx, "listen "+notifyChannel); err != nil {
		return err
	}
	// A database broadcast inserts into today's partition of realtime.messages.
	if err := EnsurePartitions(l.ctx, conn); err != nil {
		l.t.log().Warn("realtime: cannot create message partitions", "err", err)
	}
	l.t.db.partsMu.Lock()
	l.t.db.partsAt = time.Now()
	l.t.db.partsMu.Unlock()
	l.once.Do(func() { close(l.ready) })
	// Partitions: keep today's and the next days' tables around.
	lastPart := time.Now()
	for {
		wctx, wcancel := context.WithTimeout(l.ctx, time.Minute)
		n, err := conn.WaitForNotification(wctx)
		wcancel()
		if l.ctx.Err() != nil {
			return l.ctx.Err()
		}
		if err != nil {
			if wctx.Err() != nil { // only the minute timer
				if time.Since(lastPart) > time.Hour {
					pctx, pcancel := context.WithTimeout(l.ctx, 20*time.Second)
					_ = EnsurePartitions(pctx, conn)
					pcancel()
					lastPart = time.Now()
				}
				continue
			}
			return err
		}
		l.handle(n.Payload)
	}
}

type notifyMsg struct {
	ID      string          `json:"id"`
	At      string          `json:"at"`
	Topic   string          `json:"topic"`
	Event   string          `json:"event"`
	Private bool            `json:"private"`
	Payload json.RawMessage `json:"payload"`
	Fetch   bool            `json:"fetch"`
}

// handle fans one message out.
func (l *msgListener) handle(payload string) {
	var m notifyMsg
	if err := json.Unmarshal([]byte(payload), &m); err != nil {
		return
	}
	enc := encJSON
	data := []byte(m.Payload)
	if m.Fetch {
		var topic, event *string
		var private *bool
		var js *string
		var bin []byte
		pool, err := l.t.db.get(l.ctx)
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(l.ctx, 10*time.Second)
		defer cancel()
		err = pool.QueryRow(ctx, `select topic, event, private, payload::text, binary_payload from realtime.messages where id = $1::uuid and inserted_at = $2::timestamp`,
			m.ID, m.At).Scan(&topic, &event, &private, &js, &bin)
		if err != nil || topic == nil {
			if err != nil && err != pgx.ErrNoRows {
				l.t.log().Warn("realtime: cannot read broadcast message", "err", err)
			}
			return
		}
		m.Topic = *topic
		if event != nil {
			m.Event = *event
		}
		m.Private = private != nil && *private
		switch {
		case bin != nil:
			enc, data = encBinary, bin
		case js != nil:
			data = []byte(*js)
		}
	}
	if len(data) == 0 {
		data = []byte("null")
	}
	tp := l.t.topic(topicKey("realtime:"+m.Topic, m.Private), false)
	if tp == nil {
		return
	}
	meta, _ := json.Marshal(map[string]string{"id": m.ID})
	tp.fanout(&bcast{topic: "realtime:" + m.Topic, event: m.Event, payload: data, enc: enc, meta: meta}, nil)
}
