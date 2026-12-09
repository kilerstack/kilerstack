package migrate

import (
	"context"
	"net/http"
)

// ctxBackground returns a context that outlives the request, for cleanup
// calls such as closing a connection.
func ctxBackground(r *http.Request) context.Context { return context.WithoutCancel(r.Context()) }
