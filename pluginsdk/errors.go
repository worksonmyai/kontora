package pluginsdk

import (
	"errors"
	"time"

	"github.com/worksonmyai/kontora/internal/pluginwire"
)

type permanentError struct{ error }

func (e permanentError) Unwrap() error { return e.error }

// Permanent marks an error as non-retryable. It returns nil if err is nil.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return permanentError{err}
}

type retryError struct {
	error
	after time.Duration
}

func (e retryError) Unwrap() error { return e.error }

// RetryAfter wraps err with a retry delay hint for Kontora. Return the wrapped
// error from the handler. RetryAfter returns err unchanged if err is nil or after is not positive.
func RetryAfter(err error, after time.Duration) error {
	if err == nil || after <= 0 {
		return err
	}
	return retryError{err, after}
}

func handlerError(err error) *pluginwire.Error {
	_, permanent := errors.AsType[permanentError](err)
	data := &pluginwire.ErrorData{Permanent: permanent}
	if retry, ok := errors.AsType[retryError](err); ok {
		data.RetryAfter = durationString(retry.after)
	}
	return &pluginwire.Error{Code: pluginwire.HandlerError, Message: err.Error(), Data: data}
}

func durationString(d time.Duration) string {
	if d > 0 {
		return d.String()
	}
	return ""
}
