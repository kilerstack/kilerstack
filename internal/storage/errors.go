package storage

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5/pgconn"
)

// apiError is an error with an HTTP status. Its JSON shape matches Supabase:
// {"statusCode":"404","error":"not_found","message":"..."}.
type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string { return e.Message }

func newErr(status int, code, msg string) *apiError {
	return &apiError{Status: status, Code: code, Message: msg}
}

// Ready-made errors.
var (
	errBucketNotFound = newErr(http.StatusNotFound, "not_found", "Bucket not found")
	errObjectNotFound = newErr(http.StatusNotFound, "not_found", "Object not found")
	errDuplicate      = newErr(http.StatusConflict, "Duplicate", "The resource already exists")
	errForbidden      = newErr(http.StatusForbidden, "Unauthorized", "new row violates row-level security policy")
)

func badRequest(msg string) *apiError { return newErr(http.StatusBadRequest, "InvalidRequest", msg) }

// ErrorStatus converts any error of this package to an HTTP status and a
// message. The admin API uses it. Unknown errors become 500 with a generic
// message (details go to the log).
func ErrorStatus(err error) (int, string) {
	e := toAPIError(err)
	return e.Status, e.Message
}

// toAPIError maps database and file errors to API errors.
func toAPIError(err error) *apiError {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae
	}
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		switch pe.Code {
		case "42501": // insufficient_privilege: RLS or missing grant
			return errForbidden
		case "23505": // unique_violation
			return errDuplicate
		case "23503": // foreign_key_violation
			return newErr(http.StatusConflict, "Conflict", "The resource is referenced by another resource")
		case "23514", "22P02", "22001", "22021": // check, bad text, too long, bad encoding
			return badRequest("Invalid request: " + pe.Message)
		}
	}
	if errors.Is(err, context.Canceled) {
		return newErr(499, "canceled", "Request canceled")
	}
	slog.Error("storage: internal error", "err", err)
	return newErr(http.StatusInternalServerError, "internal", "Internal server error")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, err error) {
	e := toAPIError(err)
	writeJSON(w, e.Status, map[string]string{
		"statusCode": strconv.Itoa(e.Status),
		"error":      e.Code,
		"message":    e.Message,
	})
}
