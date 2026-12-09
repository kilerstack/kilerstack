package server

import (
	"context"
	"sync"

	"github.com/kilerstack/kilerstack/internal/app"
)

// Background tasks run in their own goroutine while `kilerstack serve` is up.
// A feature package registers one from init():
//
//	server.RegisterBackground("backup", func(ctx context.Context, a *app.App) { ... })
//
// The function must return when ctx ends. A panic is not recovered: keep the
// task simple and log errors.
type backgroundFunc struct {
	name string
	fn   func(ctx context.Context, a *app.App)
}

var (
	bgMu    sync.Mutex
	bgTasks []backgroundFunc
)

// RegisterBackground adds a serve-time goroutine. Call it from init().
func RegisterBackground(name string, fn func(ctx context.Context, a *app.App)) {
	bgMu.Lock()
	defer bgMu.Unlock()
	bgTasks = append(bgTasks, backgroundFunc{name, fn})
}

func startBackground(ctx context.Context, a *app.App) {
	bgMu.Lock()
	tasks := append([]backgroundFunc(nil), bgTasks...)
	bgMu.Unlock()
	for _, t := range tasks {
		a.Log.Info("starting background task", "name", t.name)
		go t.fn(ctx, a)
	}
}
