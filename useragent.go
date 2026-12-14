package main

import "net/http"

// defaultUserAgent looks like Chrome on Android, the browser Jejak Ranger is
// mostly used from. Go's own "Go-http-client/1.1" is often refused (403) by
// Cloudflare, which sits in front of jejakin.com.
const defaultUserAgent = "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 " +
	"(KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36"

// userAgentTransport sets the User-Agent on every request that doesn't
// already have one, so it covers both the Keycloak token request and the API
// call. A User-Agent in API_HEADERS still wins for the API call.
type userAgentTransport struct {
	ua   string
	base http.RoundTripper
}

func (t *userAgentTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.ua != "" && req.Header.Get("User-Agent") == "" {
		req = req.Clone(req.Context()) // a RoundTripper must not modify the caller's request
		req.Header.Set("User-Agent", t.ua)
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(req)
}
