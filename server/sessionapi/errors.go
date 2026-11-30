package sessionapi

import "errors"

var (
	// ErrNotImplemented is returned by ConversationStoreFuncs for a missing hook.
	ErrNotImplemented = errors.New("sessionapi: not implemented")
	// ErrNotFound maps to HTTP 404.
	ErrNotFound = errors.New("sessionapi: not found")
	// ErrInvalid maps to HTTP 400.
	ErrInvalid = errors.New("sessionapi: invalid request")
	// ErrUnauthorized maps to HTTP 401.
	ErrUnauthorized = errors.New("sessionapi: unauthorized")
	// ErrForbidden maps to HTTP 403.
	ErrForbidden = errors.New("sessionapi: forbidden")
	// ErrConflict maps to HTTP 409.
	ErrConflict = errors.New("sessionapi: conflict")
)
