package gateway

import (
	"net/http"
	"net/url"
	"strings"
)

const defaultAllowHeaders = "authorization, x-client-info, apikey, content-type, prefer, range, " +
	"accept-profile, content-profile, x-supabase-api-version, x-upsert, cache-control, x-region"

// setCORS sets the headers every response carries. Browsers read the
// response through them. Upstream Access-Control-* headers are removed in the
// proxy, so these are the only ones.
func setCORS(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Expose-Headers",
		"*, Content-Range, Content-Location, Location, Content-Disposition, X-Supabase-Api-Version, Retry-After")
}

func isPreflight(r *http.Request) bool {
	return r.Method == http.MethodOptions && r.Header.Get("Origin") != "" &&
		r.Header.Get("Access-Control-Request-Method") != ""
}

// answerPreflight replies to a CORS preflight. It needs no apikey and no
// project lookup, so it leaks nothing.
func answerPreflight(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, HEAD, OPTIONS")
	allow := defaultAllowHeaders
	if req := strings.TrimSpace(r.Header.Get("Access-Control-Request-Headers")); req != "" {
		allow = defaultAllowHeaders + ", " + req
	}
	h.Set("Access-Control-Allow-Headers", allow)
	h.Set("Access-Control-Max-Age", "86400")
	h.Add("Vary", "Access-Control-Request-Headers")
	w.WriteHeader(http.StatusNoContent)
}

func unescapePath(p string) string {
	if u, err := url.PathUnescape(p); err == nil {
		return u
	}
	return p
}
