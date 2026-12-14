package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestUserAgentOnTokenAndAPI(t *testing.T) {
	var tokenUA, apiUA string
	kc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenUA = r.Header.Get("User-Agent")
		fmt.Fprint(w, `{"access_token":"tok","expires_in":300}`)
	}))
	defer kc.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiUA = r.Header.Get("User-Agent")
	}))
	defer api.Close()

	t.Setenv("API_URL", api.URL)
	t.Setenv("KEYCLOAK_TOKEN_URL", kc.URL)
	t.Setenv("KEYCLOAK_CLIENT_ID", "jejak-ranger")
	t.Setenv("KEYCLOAK_USERNAME", "you@jejakin.com")
	t.Setenv("KEYCLOAK_PASSWORD", "x")

	send := func() {
		cfg, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		client := &http.Client{Timeout: 5 * time.Second, Transport: &userAgentTransport{ua: cfg.userAgent}}
		tg := target{url: cfg.url, tokens: &tokenSource{cfg: cfg.auth, client: client}}
		if err := call(context.Background(), client, cfg, cfg.payloads[0], tg); err != nil {
			t.Fatal(err)
		}
	}

	// Default: a browser User-Agent, never Go's own.
	send()
	if tokenUA != defaultUserAgent || apiUA != defaultUserAgent {
		t.Errorf("default UA: token=%q api=%q", tokenUA, apiUA)
	}
	if strings.Contains(apiUA, "Go-http-client") {
		t.Error("Go's default User-Agent leaked through")
	}

	// USER_AGENT replaces it on both requests.
	t.Setenv("USER_AGENT", "MyAgent/1.0")
	send()
	if tokenUA != "MyAgent/1.0" || apiUA != "MyAgent/1.0" {
		t.Errorf("USER_AGENT: token=%q api=%q", tokenUA, apiUA)
	}

	// A User-Agent in API_HEADERS wins for the API call only.
	t.Setenv("API_HEADERS", "User-Agent: FromHeaders/2.0")
	send()
	if tokenUA != "MyAgent/1.0" || apiUA != "FromHeaders/2.0" {
		t.Errorf("API_HEADERS: token=%q api=%q", tokenUA, apiUA)
	}
}
