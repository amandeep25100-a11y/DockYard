package api

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/dockyard/dockyard/internal/store"
)

// serverErr logs the real error and returns a generic message: internal details
// (SQL text, Docker socket paths) must never leak through the API.
func serverErr(w http.ResponseWriter, log *slog.Logger, op string, err error) {
	if log != nil {
		log.Error("api operation failed", "op", op, "error", err)
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		notFound(w, "not_found", "resource not found")
	case errors.Is(err, store.ErrForbidden):
		forbidden(w, "forbidden", "not permitted")
	case errors.Is(err, store.ErrConflict):
		conflict(w, "conflict", "the request conflicts with the current state")
	default:
		serverError(w, "internal server error")
	}
}
