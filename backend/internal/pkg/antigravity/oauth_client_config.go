package antigravity

// OAuthClientSecret resolves the same effective configuration used by the
// existing authorization and refresh clients. Callers must never expose the
// value through account metadata, errors, or diagnostics.
func OAuthClientSecret() (string, error) {
	return getClientSecret()
}
