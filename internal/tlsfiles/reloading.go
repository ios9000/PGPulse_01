package tlsfiles

import (
	"log/slog"
	"sync"
	"time"
)

const (
	// expiryWarning is how long before a certificate expires the log starts
	// to warn about it.
	expiryWarning = 30 * 24 * time.Hour
	// expiryCheckInterval is how often that warning is repeated.
	expiryCheckInterval = 24 * time.Hour
)

// Reloading holds a value built from files and builds it again when one of
// them changes.
type Reloading[T any] struct {
	build    func(*Set) (T, error)
	replaced func(old T) // may be nil
	logger   *slog.Logger
	now      func() time.Time

	mu         sync.Mutex
	value      T
	files      *Set
	reloadErr  string    // last logged reload failure, to log each one once
	nextExpiry time.Time // when to look at certificate expiry again
}

// Load builds the value for the first time. Any problem with a file is an
// error, so a caller that starts with a broken file can stop. An expired
// certificate is the exception: it is logged, because it affects only the
// connections that use it. After a reload, replaced gets the previous value.
func Load[T any](logger *slog.Logger, build func(*Set) (T, error), replaced func(old T)) (*Reloading[T], error) {
	r := &Reloading[T]{build: build, replaced: replaced, logger: logger, now: time.Now, files: &Set{}}
	value, err := build(r.files)
	if err != nil {
		return nil, err
	}
	r.value = value
	r.warnExpiry()
	return r, nil
}

// Get returns the value for the files as they are now. When one of them
// changed, all are read again. If that fails, for example because a new
// certificate is in place but its key is not yet, the previous value stays in
// use and the next call tries again.
func (r *Reloading[T]) Get() T {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.files.changed() {
		files := &Set{}
		value, err := r.build(files)
		switch {
		case err == nil:
			old := r.value
			r.value, r.files, r.reloadErr, r.nextExpiry = value, files, "", time.Time{}
			r.logger.Info("certificate or secret files reloaded")
			if r.replaced != nil {
				r.replaced(old)
			}
		case err.Error() != r.reloadErr:
			r.reloadErr = err.Error()
			r.logger.Error("certificate or secret files changed but cannot be used, keeping the previous ones", "err", err)
		}
	}
	if !r.now().Before(r.nextExpiry) {
		r.warnExpiry()
	}
	return r.value
}

func (s *Set) changed() bool {
	for _, f := range s.stamps {
		if f.changed() {
			return true
		}
	}
	return false
}

// warnExpiry logs certificates that have expired or soon will.
func (r *Reloading[T]) warnExpiry() {
	now := r.now()
	r.nextExpiry = now.Add(expiryCheckInterval)
	for _, c := range r.files.certs {
		attrs := []any{"file", c.file, "subject", c.subject, "not_after", c.notAfter.UTC().Format(time.RFC3339)}
		switch left := c.notAfter.Sub(now); {
		case left <= 0:
			r.logger.Error("certificate has expired, connections that use it will fail", attrs...)
		case left < expiryWarning:
			r.logger.Warn("certificate expires soon", append(attrs, "days_left", int(left.Hours()/24))...)
		}
	}
}
