package ingest

import "fmt"

// PermanentError marks invalid source provenance or content. Operators must
// repair the source and explicitly release it; retries cannot repair it.
type PermanentError struct{ Cause error }

func (e *PermanentError) Error() string { return e.Cause.Error() }
func (e *PermanentError) Unwrap() error { return e.Cause }
func Permanent(format string, args ...any) error {
	return &PermanentError{Cause: fmt.Errorf(format, args...)}
}
