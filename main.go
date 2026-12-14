package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // embed zone data so TIMEZONE works on Windows too
)

type config struct {
	url          string
	method       string
	headers      http.Header
	payloads     []payload // always at least one; sent in rotation
	stateFile    string
	times        []clock
	loc          *time.Location
	weekdaysOnly bool
	skipDates    []dateRange
	jitter       time.Duration
	auth         authConfig
	userAgent    string
	runOnStart   bool
	maxRetries   int
}

// payload is one request body option: either a raw body or a multipart form
// (or neither, for a request with no body).
type payload struct {
	body   string
	form   []formField
	source string // file it came from, for logs (PAYLOAD_DIR only)
}

// formField is one multipart field; when isFile is set, value is a file path.
type formField struct {
	name, value string
	isFile      bool
}

// clock is one daily run time. label, when set, replaces {label} in API_URL,
// e.g. "in" or "out" for .../clock-{label}.
type clock struct {
	hour, min int
	label     string
}

func (c clock) String() string {
	if c.label != "" {
		return fmt.Sprintf("%02d:%02d=%s", c.hour, c.min, c.label)
	}
	return fmt.Sprintf("%02d:%02d", c.hour, c.min)
}

// labelAt returns the label of the run time that slot falls on.
func labelAt(slot time.Time, cfg config) string {
	for _, c := range cfg.times {
		if c.hour == slot.Hour() && c.min == slot.Minute() {
			return c.label
		}
	}
	return ""
}

// labelForNow picks the label for an unscheduled run (RUN_ON_START): the
// latest run time today that has already passed, else the first one.
func labelForNow(now time.Time, cfg config) string {
	label := cfg.times[0].label
	mins := now.Hour()*60 + now.Minute()
	for _, c := range cfg.times {
		if c.hour*60+c.min <= mins {
			label = c.label
		}
	}
	return label
}

func main() {
	envFile := getenv("ENV_FILE", ".env")
	if loaded, err := loadEnvFile(envFile); err != nil {
		log.Fatalf("env file error: %v", err)
	} else if loaded {
		log.Printf("loaded settings from %s", envFile)
	}

	cfg, err := loadConfig()
	if err != nil {
		log.Fatalf("config error: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	client := &http.Client{
		Timeout:   30 * time.Second,
		Transport: &userAgentTransport{ua: cfg.userAgent},
	}

	log.Printf("scheduler started: %s %s at %v (%s), %d payload option(s)",
		cfg.method, cfg.url, cfg.times, cfg.loc, len(cfg.payloads))

	var tokens *tokenSource
	if cfg.auth.enabled() {
		tokens = &tokenSource{cfg: cfg.auth, client: client}
		log.Printf("logging in as %s via %s", cfg.auth.username, cfg.auth.tokenURL)
	}

	rot := newRotation(cfg.stateFile, cfg.payloads)
	// run sends one request. day is the run's scheduled date, which picks the
	// payload group so every run on one day uses the same location.
	run := func(label string, day time.Time) {
		i := rot.pick(day.Format("2006-01-02"))
		if len(cfg.payloads) > 1 {
			log.Printf("sending %s (group %s)", cfg.payloads[i].source, rot.group())
		}
		tg := target{url: strings.ReplaceAll(cfg.url, "{label}", label), tokens: tokens}
		log.Printf("%s %s", cfg.method, tg.url)
		callWithRetry(ctx, client, cfg, cfg.payloads[i], tg)
		if ctx.Err() == nil { // interrupted runs keep their turn
			rot.done()
		}
	}

	if cfg.runOnStart {
		now := time.Now().In(cfg.loc)
		run(labelForNow(now, cfg), now)
	}

	// cursor is the last scheduled slot handled. Slots are tracked by their
	// un-jittered time so a run moved earlier by jitter is not repeated.
	cursor := time.Now().In(cfg.loc)
	for {
		slot := nextRun(cursor, cfg)
		if slot.IsZero() {
			log.Println("no run day left in the next two years (check SKIP_DATES); stopping")
			return
		}
		cursor = slot

		// A slot whose whole jitter window has passed was missed (for example
		// the computer was asleep): skip it instead of firing late.
		if time.Now().After(slot.Add(cfg.jitter)) {
			log.Printf("missed run at %s, skipping", slot.Format(time.RFC1123))
			continue
		}

		at := slot.Add(jitterOffset(cfg.jitter))
		if cfg.jitter > 0 {
			off := at.Sub(slot)
			sign := "+"
			if off < 0 {
				sign, off = "-", -off
			}
			log.Printf("next run at %s (%s %s%s jitter)", at.Format(time.RFC1123),
				slot.Format("15:04"), sign, off)
		} else {
			log.Printf("next run at %s", at.Format(time.RFC1123))
		}

		timer := time.NewTimer(time.Until(at)) // fires at once if at is already past
		select {
		case <-ctx.Done():
			timer.Stop()
			log.Println("shutting down")
			return
		case <-timer.C:
			run(labelAt(slot, cfg), slot)
		}
	}
}

// jitterOffset returns a random offset in [-j, +j], rounded to the second.
func jitterOffset(j time.Duration) time.Duration {
	if j <= 0 {
		return 0
	}
	secs := int64(j / time.Second)
	return time.Duration(rand.Int64N(2*secs+1)-secs) * time.Second
}

// nextRun returns the earliest scheduled time strictly after now, or the zero
// time if every day in the next two years is skipped.
func nextRun(now time.Time, cfg config) time.Time {
	for day := 0; day < 2*366; day++ {
		d := now.AddDate(0, 0, day)
		if skipDay(d, cfg) {
			continue
		}
		for _, c := range cfg.times {
			t := time.Date(d.Year(), d.Month(), d.Day(), c.hour, c.min, 0, 0, cfg.loc)
			if t.After(now) {
				return t
			}
		}
	}
	return time.Time{}
}

// skipDay reports whether no run should happen on d's date.
func skipDay(d time.Time, cfg config) bool {
	wd := d.Weekday()
	if cfg.weekdaysOnly && (wd == time.Saturday || wd == time.Sunday) {
		return true
	}
	date := d.Format("2006-01-02")
	for _, r := range cfg.skipDates {
		if date >= r.from && date <= r.to {
			return true
		}
	}
	return false
}

// dateRange is an inclusive range of YYYY-MM-DD dates.
type dateRange struct{ from, to string }

// parseSkipDates parses "2026-12-25, 2026-12-29..2026-12-31" into ranges.
func parseSkipDates(s string) ([]dateRange, error) {
	var out []dateRange
	for _, item := range strings.Split(s, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		from, to, isRange := strings.Cut(item, "..")
		from, to = strings.TrimSpace(from), strings.TrimSpace(to)
		if !isRange {
			to = from
		}
		for _, d := range []string{from, to} {
			if _, err := time.Parse("2006-01-02", d); err != nil {
				return nil, fmt.Errorf("invalid date %q, want YYYY-MM-DD", d)
			}
		}
		if to < from {
			return nil, fmt.Errorf("range %q ends before it starts", item)
		}
		out = append(out, dateRange{from, to})
	}
	return out, nil
}

// target is one run's destination: the URL (with {label} filled in) and the
// token source, which is nil when no Keycloak login is configured.
type target struct {
	url    string
	tokens *tokenSource
}

func callWithRetry(ctx context.Context, client *http.Client, cfg config, p payload, tg target) {
	backoff := 10 * time.Second
	for attempt := 0; attempt <= cfg.maxRetries; attempt++ {
		if attempt > 0 {
			log.Printf("retrying in %s (attempt %d/%d)", backoff, attempt, cfg.maxRetries)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff *= 2
		}
		if err := call(ctx, client, cfg, p, tg); err != nil {
			log.Printf("request failed: %v", err)
			continue
		}
		return
	}
	log.Printf("giving up after %d retries", cfg.maxRetries)
}

func call(ctx context.Context, client *http.Client, cfg config, p payload, tg target) error {
	var token string
	if tg.tokens != nil {
		var err error
		if token, err = tg.tokens.Token(ctx); err != nil {
			return err
		}
	}

	var body io.Reader
	var contentType string
	switch {
	case len(p.form) > 0:
		// Build the form on every call so files are re-read each time.
		buf, ct, err := buildForm(p.form)
		if err != nil {
			return fmt.Errorf("build form: %w", err)
		}
		body, contentType = buf, ct
	case p.body != "":
		body = strings.NewReader(p.body)
	}
	req, err := http.NewRequestWithContext(ctx, cfg.method, tg.url, body)
	if err != nil {
		return err
	}
	req.Header = cfg.headers.Clone()
	if contentType != "" {
		req.Header.Set("Content-Type", contentType) // must carry the boundary
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	log.Printf("response %s: %s", resp.Status, strings.TrimSpace(string(respBody)))

	if resp.StatusCode == http.StatusUnauthorized && tg.tokens != nil {
		tg.tokens.Invalidate() // the retry logs in again
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("unexpected status %s", resp.Status)
	}
	return nil
}

// buildForm encodes fields as multipart/form-data and returns the body and
// its Content-Type header (which includes the boundary).
func buildForm(fields []formField) (*bytes.Buffer, string, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	quote := strings.NewReplacer(`\`, `\\`, `"`, `\"`)

	for _, f := range fields {
		if !f.isFile {
			if err := w.WriteField(f.name, f.value); err != nil {
				return nil, "", err
			}
			continue
		}
		data, err := os.ReadFile(f.value)
		if err != nil {
			return nil, "", err
		}
		ct := mime.TypeByExtension(filepath.Ext(f.value))
		if ct == "" {
			ct = "application/octet-stream"
		}
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`,
			quote.Replace(f.name), quote.Replace(filepath.Base(f.value))))
		h.Set("Content-Type", ct)
		part, err := w.CreatePart(h)
		if err != nil {
			return nil, "", err
		}
		if _, err := part.Write(data); err != nil {
			return nil, "", err
		}
	}
	if err := w.Close(); err != nil {
		return nil, "", err
	}
	return &buf, w.FormDataContentType(), nil
}

// parseForm parses API_FORM-style fields separated by ";".
func parseForm(s string) ([]formField, error) {
	return parseFormItems(strings.Split(s, ";"), "")
}

// loadFormDir reads every *.form file in dir, sorted by name, as one
// multipart payload each.
func loadFormDir(dir string) ([]payload, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.form"))
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no *.form files in %s", dir)
	}
	sort.Strings(paths)

	var out []payload
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		lines := strings.Split(strings.TrimPrefix(string(data), "\ufeff"), "\n")
		form, err := parseFormItems(lines, filepath.Dir(p))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		if len(form) == 0 {
			return nil, fmt.Errorf("%s: no fields", p)
		}
		out = append(out, payload{form: form, source: filepath.Base(p)})
	}
	return out, nil
}

// parseFormItems parses "name=value" / "name=@path" items, skipping blanks
// and "#" comments. Relative file paths are resolved against baseDir.
func parseFormItems(items []string, baseDir string) ([]formField, error) {
	var fields []formField
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" || strings.HasPrefix(item, "#") {
			continue
		}
		k, v, ok := strings.Cut(item, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !ok || k == "" {
			return nil, fmt.Errorf("invalid form field %q, want \"name=value\" or \"name=@path\"", item)
		}
		f := formField{name: k, value: v}
		if strings.HasPrefix(v, "@") {
			f.isFile, f.value = true, strings.TrimPrefix(v, "@")
			if baseDir != "" && !filepath.IsAbs(f.value) {
				f.value = filepath.Join(baseDir, f.value)
			}
			if _, err := os.Stat(f.value); err != nil {
				return nil, fmt.Errorf("form file for %q: %w", k, err)
			}
		}
		fields = append(fields, f)
	}
	return fields, nil
}

func loadConfig() (config, error) {
	cfg := config{
		url:       os.Getenv("API_URL"),
		headers:   http.Header{},
		stateFile: getenv("STATE_FILE", "attendance.state"),
	}
	if cfg.url == "" {
		return cfg, errors.New("API_URL is required")
	}
	auth, err := loadAuthConfig()
	if err != nil {
		return cfg, err
	}
	cfg.auth = auth

	rawBody, rawForm := os.Getenv("API_BODY"), os.Getenv("API_FORM")
	payloadDir := strings.TrimSpace(os.Getenv("PAYLOAD_DIR"))
	set := 0
	for _, s := range []string{rawBody, rawForm, payloadDir} {
		if strings.TrimSpace(s) != "" {
			set++
		}
	}
	if set > 1 {
		return cfg, errors.New("set only one of API_BODY, API_FORM or PAYLOAD_DIR")
	}
	if payloadDir != "" {
		ps, err := loadFormDir(payloadDir)
		if err != nil {
			return cfg, fmt.Errorf("PAYLOAD_DIR: %w", err)
		}
		cfg.payloads = ps
	}
	for i, s := range splitOptions(rawForm) {
		form, err := parseForm(s)
		if err != nil {
			return cfg, fmt.Errorf("API_FORM option %d: %w", i+1, err)
		}
		cfg.payloads = append(cfg.payloads, payload{form: form})
	}
	for _, s := range splitOptions(rawBody) {
		cfg.payloads = append(cfg.payloads, payload{body: s})
	}
	isForm := len(cfg.payloads) > 0 && len(cfg.payloads[0].form) > 0
	if len(cfg.payloads) == 0 {
		cfg.payloads = []payload{{}} // request without a body
	}

	defaultMethod := "GET"
	if isForm {
		defaultMethod = "POST"
	}
	cfg.method = strings.ToUpper(getenv("API_METHOD", defaultMethod))

	for _, h := range strings.Split(os.Getenv("API_HEADERS"), ";") {
		h = strings.TrimSpace(h)
		if h == "" {
			continue
		}
		k, v, ok := strings.Cut(h, ":")
		if !ok {
			return cfg, fmt.Errorf("invalid header %q, want \"Key: Value\"", h)
		}
		cfg.headers.Add(strings.TrimSpace(k), strings.TrimSpace(v))
	}

	for _, s := range strings.Split(getenv("SCHEDULE_TIMES", "08:00"), ",") {
		hhmm, label, _ := strings.Cut(strings.TrimSpace(s), "=")
		t, err := time.Parse("15:04", strings.TrimSpace(hhmm))
		if err != nil {
			return cfg, fmt.Errorf("invalid time %q, want HH:MM or HH:MM=label", s)
		}
		c := clock{t.Hour(), t.Minute(), strings.TrimSpace(label)}
		if strings.Contains(cfg.url, "{label}") && c.label == "" {
			return cfg, fmt.Errorf("API_URL uses {label}, so time %q needs one, e.g. %s=in", s, c)
		}
		cfg.times = append(cfg.times, c)
	}
	sort.Slice(cfg.times, func(i, j int) bool {
		a, b := cfg.times[i], cfg.times[j]
		return a.hour*60+a.min < b.hour*60+b.min
	})

	loc, err := time.LoadLocation(getenv("TIMEZONE", "Local"))
	if err != nil {
		return cfg, fmt.Errorf("invalid TIMEZONE: %w", err)
	}
	cfg.loc = loc

	cfg.weekdaysOnly, _ = strconv.ParseBool(os.Getenv("WEEKDAYS_ONLY"))
	if cfg.skipDates, err = parseSkipDates(os.Getenv("SKIP_DATES")); err != nil {
		return cfg, fmt.Errorf("SKIP_DATES: %w", err)
	}
	if s := strings.TrimSpace(os.Getenv("JITTER")); s != "" {
		cfg.jitter, err = time.ParseDuration(s)
		if err != nil || cfg.jitter < 0 || cfg.jitter > 12*time.Hour {
			return cfg, fmt.Errorf("JITTER: want a duration from 0 to 12h such as 30m, got %q", s)
		}
	}
	cfg.runOnStart, _ = strconv.ParseBool(os.Getenv("RUN_ON_START"))
	cfg.userAgent = strings.TrimSpace(getenv("USER_AGENT", defaultUserAgent))

	cfg.maxRetries, err = strconv.Atoi(getenv("MAX_RETRIES", "3"))
	if err != nil || cfg.maxRetries < 0 {
		return cfg, errors.New("MAX_RETRIES must be a non-negative integer")
	}
	return cfg, nil
}

// splitOptions splits a list of payload options on "||", dropping empty ones.
func splitOptions(s string) []string {
	var out []string
	for _, opt := range strings.Split(s, "||") {
		if opt = strings.TrimSpace(opt); opt != "" {
			out = append(out, opt)
		}
	}
	return out
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
