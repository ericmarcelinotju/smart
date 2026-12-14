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

// fakeKeycloak answers the password grant the way Keycloak does and counts
// how many tokens it issued.
func fakeKeycloak(t *testing.T, issued *int) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/realms/jejakin/protocol/openid-connect/token" {
			http.NotFound(w, r)
			return
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/x-www-form-urlencoded" {
			t.Errorf("token request content type %q", ct)
		}
		r.ParseForm()
		want := map[string]string{
			"grant_type": "password", "client_id": "jejak-ranger",
			"username": "you@jejakin.com", "scope": "openid email profile",
		}
		for k, v := range want {
			if got := r.PostForm.Get(k); got != v {
				t.Errorf("token form %s = %q, want %q", k, got, v)
			}
		}
		if r.PostForm.Has("client_secret") {
			t.Error("public client must not send client_secret")
		}
		w.Header().Set("Content-Type", "application/json")
		if r.PostForm.Get("password") != "s3cret" {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":"invalid_grant","error_description":"Invalid user credentials"}`)
			return
		}
		*issued++
		fmt.Fprintf(w, `{"access_token":"tok-%d","expires_in":43200,"token_type":"Bearer"}`, *issued)
	}))
}

func setKeycloakEnv(t *testing.T, issuer string) {
	t.Setenv("KEYCLOAK_ISSUER", issuer+"/realms/jejakin")
	t.Setenv("KEYCLOAK_CLIENT_ID", "jejak-ranger")
	t.Setenv("KEYCLOAK_USERNAME", "you@jejakin.com")
	t.Setenv("KEYCLOAK_PASSWORD", "s3cret")
}

func TestClockInWithToken(t *testing.T) {
	issued := 0
	kc := fakeKeycloak(t, &issued)
	defer kc.Close()

	var paths, auths []string
	rejectNext := false
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		auths = append(auths, r.Header.Get("Authorization"))
		if rejectNext {
			rejectNext = false
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"success":true}`)
	}))
	defer api.Close()

	setKeycloakEnv(t, kc.URL)
	t.Setenv("API_URL", api.URL+"/api/v1/attendance/clock-{label}")
	t.Setenv("SCHEDULE_TIMES", "08:00=in,17:00=out")
	t.Setenv("PAYLOAD_DIR", "examples/sample")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}

	loc := cfg.loc
	morning := time.Date(2026, 12, 14, 8, 0, 0, 0, loc)
	evening := time.Date(2026, 12, 14, 17, 0, 0, 0, loc)
	if labelAt(morning, cfg) != "in" || labelAt(evening, cfg) != "out" {
		t.Fatalf("labels: %q %q", labelAt(morning, cfg), labelAt(evening, cfg))
	}

	ts := &tokenSource{cfg: cfg.auth, client: http.DefaultClient}
	send := func(label string) error {
		tg := target{url: strings.ReplaceAll(cfg.url, "{label}", label), tokens: ts}
		return call(context.Background(), http.DefaultClient, cfg, cfg.payloads[0], tg)
	}

	if err := send("in"); err != nil {
		t.Fatal(err)
	}
	if err := send("out"); err != nil { // reuses the cached token
		t.Fatal(err)
	}
	rejectNext = true
	if err := send("in"); err == nil { // 401 drops the token...
		t.Fatal("expected 401 error")
	}
	if err := send("in"); err != nil { // ...so the retry logs in again
		t.Fatal(err)
	}

	wantPaths := []string{"/api/v1/attendance/clock-in", "/api/v1/attendance/clock-out",
		"/api/v1/attendance/clock-in", "/api/v1/attendance/clock-in"}
	wantAuths := []string{"Bearer tok-1", "Bearer tok-1", "Bearer tok-1", "Bearer tok-2"}
	for i := range wantPaths {
		if paths[i] != wantPaths[i] || auths[i] != wantAuths[i] {
			t.Errorf("request %d: %s %q, want %s %q", i+1, paths[i], auths[i], wantPaths[i], wantAuths[i])
		}
	}
	if issued != 2 {
		t.Errorf("issued %d tokens, want 2", issued)
	}
}

func TestTokenErrors(t *testing.T) {
	issued := 0
	kc := fakeKeycloak(t, &issued)
	defer kc.Close()
	setKeycloakEnv(t, kc.URL)
	t.Setenv("KEYCLOAK_PASSWORD", "wrong")

	a, err := loadAuthConfig()
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = fetchToken(context.Background(), http.DefaultClient, a)
	if err == nil || !strings.Contains(err.Error(), "Invalid user credentials") {
		t.Errorf("want Keycloak's error message, got %v", err)
	}

	t.Setenv("KEYCLOAK_PASSWORD", "")
	if _, err := loadAuthConfig(); err == nil || !strings.Contains(err.Error(), "KEYCLOAK_PASSWORD") {
		t.Errorf("want missing-password error, got %v", err)
	}
}

func TestLabelConfig(t *testing.T) {
	t.Setenv("API_URL", "http://example.invalid/clock-{label}")
	t.Setenv("SCHEDULE_TIMES", "08:00=in,17:00")
	if _, err := loadConfig(); err == nil {
		t.Error("expected error: 17:00 has no label but API_URL uses {label}")
	}

	t.Setenv("SCHEDULE_TIMES", "17:00=out,08:00=in")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	at := func(h, m int) string {
		return labelForNow(time.Date(2026, 12, 14, h, m, 0, 0, cfg.loc), cfg)
	}
	if at(6, 0) != "in" || at(9, 0) != "in" || at(17, 0) != "out" || at(23, 0) != "out" {
		t.Errorf("labelForNow: 06:00=%s 09:00=%s 17:00=%s 23:00=%s", at(6, 0), at(9, 0), at(17, 0), at(23, 0))
	}
}
