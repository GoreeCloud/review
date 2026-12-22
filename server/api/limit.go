package api

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/GoreeCloud/review/server/ingest"
)

// ErrRateLimited means one caller sent too many requests.
var ErrRateLimited = errors.New("rate limited")

const (
	burst        = 60               // requests a caller may send at once
	perSecond    = 5                // and how fast that allowance returns
	maxCallers   = 10000            // remembered at once
	recentOutage = 60 * time.Second // how long a failed login check counts as an outage
)

// Limiter passes logins on to another Authenticator and limits each caller. It
// counts verified callers, not network addresses, so callers behind one proxy
// do not affect each other. It also remembers whether logins can be checked.
type Limiter struct {
	next ingest.Authenticator
	now  func() time.Time

	mu      sync.Mutex
	callers map[[2]string]allowance
	failed  time.Time
}

type allowance struct {
	left float64
	at   time.Time
}

// NewLimiter wraps the real Authenticator.
func NewLimiter(next ingest.Authenticator) *Limiter {
	return &Limiter{next: next, now: time.Now, callers: map[[2]string]allowance{}}
}

// Authenticate implements ingest.Authenticator.
func (l *Limiter) Authenticate(ctx context.Context, token, scope string) (ingest.Caller, error) {
	if token == "" {
		return ingest.Caller{}, ingest.ErrUnauthenticated
	}
	caller, err := l.next.Authenticate(ctx, token, scope)
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if errors.Is(err, ingest.ErrUnavailable) {
		// A caller that hung up says nothing about the issuer.
		if ctx.Err() == nil {
			l.failed = now
		}
	} else if err == nil {
		l.failed = time.Time{}
	}
	if err != nil {
		return ingest.Caller{}, err
	}
	key := [2]string{caller.Issuer, caller.Subject}
	a, known := l.callers[key]
	if !known {
		if len(l.callers) >= maxCallers {
			l.forget(now)
		}
		if len(l.callers) >= maxCallers {
			return ingest.Caller{}, ErrRateLimited
		}
		a = allowance{burst, now}
	}
	a.left = min(burst, a.left+perSecond*max(0, now.Sub(a.at).Seconds()))
	a.at = now
	allowed := a.left >= 1
	if allowed {
		a.left--
	}
	l.callers[key] = a
	if !allowed {
		return ingest.Caller{}, ErrRateLimited
	}
	return caller, nil
}

// forget drops callers whose allowance is full again; they lose nothing.
func (l *Limiter) forget(now time.Time) {
	for key, a := range l.callers {
		if a.left+perSecond*now.Sub(a.at).Seconds() >= burst {
			delete(l.callers, key)
		}
	}
}

func (l *Limiter) failing() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.failed.IsZero() && l.now().Sub(l.failed) < recentOutage
}
