package middleware

import "context"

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
