// Package identity lets package ingest trust GoreeCloud Identity logins.
//
// It adds no token rules of its own. GoreeCloud Identity owns both the
// access-token profile (docs/SERVICE-ACCESS-TOKENS.md) and the verifier. Every login is also checked live with Identity,
// because the profile requires it for writes and personal data.
package identity

import (
	"context"
	"errors"

	"github.com/GoreeCloud/identity/integrations/oidc/accesstoken"

	"github.com/GoreeCloud/review/server/ingest"
)

// Audience is Review's own client ID. A token for any other service is refused.
const Audience = "review-api"

// Authenticator implements ingest.Authenticator.
type Authenticator struct{ verifier *accesstoken.Verifier }

// Connect prepares a verifier for one issuer. The configuration comes from the
// server's operator; Callers must list every allowed application as a person or
// service client. Intermediaries are refused: a service that forwards someone
// else's call must not be able to record decisions for them.
func Connect(ctx context.Context, c accesstoken.Config) (*Authenticator, error) {
	if c.Audience != Audience {
		return nil, accesstoken.ErrConfiguration
	}
	for _, kind := range c.Callers {
		if kind != accesstoken.Person && kind != accesstoken.Service {
			return nil, accesstoken.ErrConfiguration
		}
	}
	v, err := accesstoken.Connect(ctx, c)
	if err != nil {
		return nil, err
	}
	return &Authenticator{v}, nil
}

// Authenticate verifies a token for one exact scope.
func (a *Authenticator) Authenticate(ctx context.Context, token, scope string) (ingest.Caller, error) {
	p, err := a.verifier.VerifyOnline(ctx, token, scope)
	if err != nil {
		var denied *accesstoken.Denied
		if errors.As(err, &denied) {
			switch denied.Code {
			case accesstoken.InvalidToken:
				return ingest.Caller{}, ingest.ErrUnauthenticated
			case accesstoken.InsufficientScope:
				return ingest.Caller{}, ingest.ErrInsufficientScope
			}
		}
		return ingest.Caller{}, ingest.ErrUnavailable
	}
	return ingest.Caller{Issuer: p.Issuer, Subject: p.Subject, ClientID: p.ClientID, Person: p.CallerType == accesstoken.Person}, nil
}
