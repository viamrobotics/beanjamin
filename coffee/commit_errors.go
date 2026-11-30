package coffee

import "errors"

type committedError struct{ err error }

func (e committedError) Error() string { return e.err.Error() }
func (e committedError) Unwrap() error { return e.err }

func afterCommit(err error) error {
	return committedError{err: err}
}

func planningFailedBeforeCommit(err error) bool {
	return errors.Is(err, errMotionPlanning) && !errors.As(err, new(committedError))
}
