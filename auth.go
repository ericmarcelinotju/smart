package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// authConfig holds Keycloak settings for the OpenID Connect password grant,
// the same flow Jejak Ranger's login uses (web/auth.ts).
type authConfig struct {
	tokenURL     string
	clientID     string
	clientSecret string
	username     string
	password     string
	scope        string
}

func (a authConfig) enabled() bool { return a.tokenURL != "" }

// tokenSource fetches an access token and reuses it until shortly before it
// expires. It is only used from the scheduler goroutine, so it has no lock.
type tokenSource struct {
	cfg     authConfig
	client  *http.Client
	token   string
	expires time.Time
}

// Token returns a cached access token, or fetches a new one when there is
// none or it expires within a minute.
func (ts *tokenSource) Token(ctx context.Context) (string, error) {
	if ts.token != "" && time.Until(ts.expires) > time.Minute {
		return ts.token, nil
	}
	tok, ttl, err := fetchToken(ctx, ts.client, ts.cfg)
	if err != nil {
		return "", err
	}
	ts.token, ts.expires = tok, time.Now().Add(ttl)
	log.Printf("got access token (valid for %s)", ttl.Round(time.Second))
	return tok, nil
}

// Invalidate drops the cached token, e.g. after the API answers 401.
func (ts *tokenSource) Invalidate() { ts.token = "" }

func fetchToken(ctx context.Context, client *http.Client, a authConfig) (string, time.Duration, error) {
	form := url.Values{
		"grant_type": {"password"},
		"client_id":  {a.clientID},
		"username":   {a.username},
		"password":   {a.password},
	}
	if a.scope != "" {
		form.Set("scope", a.scope)
	}
	// jejak-ranger is a public client: Keycloak rejects a secret it doesn't
	// expect, so only send one when configured.
	if a.clientSecret != "" {
		form.Set("client_secret", a.clientSecret)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := client.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("token request: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(body, &out)

	if resp.StatusCode != http.StatusOK || out.AccessToken == "" {
		msg := out.Description
		if msg == "" {
			msg = out.Error
		}
		if msg == "" {
			msg = strings.TrimSpace(string(body))
		}
		if strings.Contains(msg, "Account is not fully set up") {
			msg += " (log in to Jejak Ranger once and set a new password first)"
		}
		return "", 0, fmt.Errorf("token request failed: %s: %s", resp.Status, msg)
	}

	ttl := time.Duration(out.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = 5 * time.Minute // same fallback Ranger uses when exp is missing
	}
	return out.AccessToken, ttl, nil
}

func loadAuthConfig() (authConfig, error) {
	a := authConfig{
		tokenURL:     strings.TrimSpace(getenv("KEYCLOAK_TOKEN_URL", "")),
		clientID:     strings.TrimSpace(getenv("KEYCLOAK_CLIENT_ID", "")),
		clientSecret: getenv("KEYCLOAK_CLIENT_SECRET", ""),
		username:     strings.TrimSpace(getenv("KEYCLOAK_USERNAME", "")),
		password:     getenv("KEYCLOAK_PASSWORD", ""),
		scope:        getenv("KEYCLOAK_SCOPE", "openid email profile"),
	}
	if issuer := strings.TrimRight(strings.TrimSpace(getenv("KEYCLOAK_ISSUER", "")), "/"); issuer != "" && a.tokenURL == "" {
		a.tokenURL = issuer + "/protocol/openid-connect/token"
	}
	if !a.enabled() {
		return a, nil
	}
	var missing []string
	for name, v := range map[string]string{
		"KEYCLOAK_CLIENT_ID": a.clientID,
		"KEYCLOAK_USERNAME":  a.username,
		"KEYCLOAK_PASSWORD":  a.password,
	} {
		if v == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return a, errors.New("Keycloak login needs " + strings.Join(missing, ", "))
	}
	return a, nil
}
