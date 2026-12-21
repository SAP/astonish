package api

// Unit tests use file:// bare remotes and httptest (http://127.0.0.1) GitHub
// fakes, so they run with the test-only transports allowed. Tests of the
// production restrictions turn these off temporarily (codeGitStrict).
func init() {
	codeGitAllowFile = true
	codeGitAllowHTTP = true
}
