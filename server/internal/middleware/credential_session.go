package middleware

import (
	"context"

	"github.com/multica-ai/multica/server/internal/auth"
)

type loginSessionContextKey struct{}

// WithLoginSession marks a request that Auth accepted on a signed-in session
// (the cookie or bearer JWT that web, desktop and mobile use). Only Auth sets
// it, so a client cannot claim it.
func WithLoginSession(ctx context.Context) context.Context {
	return context.WithValue(ctx, loginSessionContextKey{}, true)
}

// IsLoginSession reports whether Auth authenticated this request with a
// signed-in session rather than a token.
func IsLoginSession(ctx context.Context) bool {
	v, _ := ctx.Value(loginSessionContextKey{}).(bool)
	return v
}

// IsPrimaryLoginSession requires the issuance channel stamped after sign-in.
// Legacy handoff and code-exchange JWTs do not attest how their issuer signed in.
func IsPrimaryLoginSession(ctx context.Context) bool {
	if !IsLoginSession(ctx) {
		return false
	}
	principal, ok := PrincipalFromContext(ctx)
	if !ok || (principal.CredentialType != CredentialSessionCookie && principal.CredentialType != CredentialSessionBearer) {
		return false
	}
	return principal.Client == auth.SessionClientLogin || principal.Client == auth.SessionClientLoginToken
}
