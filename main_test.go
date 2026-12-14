package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestNextRun(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Jakarta")
	cfg := config{loc: loc, times: []clock{{hour: 8, min: 0}, {hour: 17, min: 30}}}

	cases := []struct {
		name, now, want string
		weekdaysOnly    bool
	}{
		{"before first", "2026-12-11 07:00", "2026-12-11 08:00", false},
		{"between", "2026-12-11 09:00", "2026-12-11 17:30", false},
		{"exactly at time", "2026-12-11 08:00", "2026-12-11 17:30", false},
		{"after last", "2026-12-11 18:00", "2026-12-12 08:00", false},
		{"friday evening, weekdays only", "2026-12-11 18:00", "2026-12-14 08:00", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg.weekdaysOnly = c.weekdaysOnly
			now, _ := time.ParseInLocation("2006-01-02 15:04", c.now, loc)
			got := nextRun(now, cfg).Format("2006-01-02 15:04")
			if got != c.want {
				t.Errorf("nextRun(%s) = %s, want %s", c.now, got, c.want)
			}
		})
	}
}

func TestCall(t *testing.T) {
	var gotMethod, gotAuth, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotMethod, gotAuth, gotBody = r.Method, r.Header.Get("Authorization"), string(b)
		w.Write([]byte("ok"))
	}))
	defer srv.Close()

	t.Setenv("API_URL", srv.URL)
	t.Setenv("API_METHOD", "post")
	t.Setenv("API_HEADERS", "Authorization: Bearer abc; Content-Type: application/json")
	t.Setenv("API_BODY", `{"a":1}`)
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := call(context.Background(), srv.Client(), cfg, cfg.payloads[0], target{url: cfg.url}); err != nil {
		t.Fatal(err)
	}
	if gotMethod != "POST" || gotAuth != "Bearer abc" || gotBody != `{"a":1}` {
		t.Errorf("got method=%s auth=%q body=%s", gotMethod, gotAuth, gotBody)
	}
}

func TestCallMultipart(t *testing.T) {
	file := filepath.Join(t.TempDir(), "photo.png")
	if err := os.WriteFile(file, []byte("PNGDATA"), 0o600); err != nil {
		t.Fatal(err)
	}

	var method, name, typ, fileName, fileType, fileData, auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		method, auth = r.Method, r.Header.Get("Authorization")
		name, typ = r.FormValue("name"), r.FormValue("type")
		f, hdr, err := r.FormFile("photo")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		defer f.Close()
		b, _ := io.ReadAll(f)
		fileName, fileType, fileData = hdr.Filename, hdr.Header.Get("Content-Type"), string(b)
		w.Write([]byte("ok"))
	}))
	defer srv.Close()

	t.Setenv("API_URL", srv.URL)
	t.Setenv("API_HEADERS", "Authorization: Bearer abc; Content-Type: application/json")
	t.Setenv("API_FORM", "name=John Doe; type=checkin; photo=@"+file)
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := call(context.Background(), srv.Client(), cfg, cfg.payloads[0], target{url: cfg.url}); err != nil {
		t.Fatal(err)
	}
	if method != "POST" || auth != "Bearer abc" || name != "John Doe" || typ != "checkin" {
		t.Errorf("got method=%s auth=%q name=%q type=%q", method, auth, name, typ)
	}
	if fileName != "photo.png" || fileType != "image/png" || fileData != "PNGDATA" {
		t.Errorf("got file=%q type=%q data=%q", fileName, fileType, fileData)
	}
}

func TestFormConfigErrors(t *testing.T) {
	t.Setenv("API_URL", "http://example.invalid")

	t.Setenv("API_FORM", "a=1")
	t.Setenv("API_BODY", "x")
	if _, err := loadConfig(); err == nil {
		t.Error("expected error when both API_BODY and API_FORM are set")
	}

	t.Setenv("API_BODY", "")
	t.Setenv("API_FORM", "photo=@does-not-exist.jpg")
	if _, err := loadConfig(); err == nil {
		t.Error("expected error for missing form file")
	}
}

func TestPayloadOptions(t *testing.T) {
	t.Setenv("API_URL", "http://example.invalid")
	t.Setenv("API_BODY", `{"type":"checkin"} || {"type":"checkout"} ||`)
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.payloads) != 2 || cfg.payloads[0].body != `{"type":"checkin"}` || cfg.payloads[1].body != `{"type":"checkout"}` {
		t.Errorf("unexpected body options: %+v", cfg.payloads)
	}

	file := filepath.Join(t.TempDir(), "a.jpg")
	os.WriteFile(file, []byte("x"), 0o600)
	t.Setenv("API_BODY", "")
	t.Setenv("API_FORM", "type=checkin; photo=@"+file+" || type=checkout")
	cfg, err = loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.payloads) != 2 || cfg.method != "POST" ||
		cfg.payloads[0].form[1].value != file || cfg.payloads[1].form[0].value != "checkout" {
		t.Errorf("unexpected form options: method=%s %+v", cfg.method, cfg.payloads)
	}

	t.Setenv("API_FORM", "")
	cfg, err = loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.payloads) != 1 || cfg.method != "GET" {
		t.Errorf("expected one empty payload and GET, got method=%s %+v", cfg.method, cfg.payloads)
	}
}

// Your real layout: three wfh files and three wfo files, with clock-in and
// clock-out each day. Each day must stay in one group, the groups alternate
// by day, and the photos inside a group keep changing, across restarts too.
func TestRotationKeepsDayTogether(t *testing.T) {
	var payloads []payload
	for _, name := range []string{"wfh-01.form", "wfh-02.form", "wfh-03.form", "wfo-01.form", "wfo-02.form", "wfo-03.form"} {
		payloads = append(payloads, payload{source: name})
	}
	path := filepath.Join(t.TempDir(), "state")

	type run struct{ day, in, out string }
	days := []string{"2026-12-14", "2026-12-15", "2026-12-16", "2026-12-17", "2026-12-18"}
	var got []run
	for i, day := range days {
		r := newRotation(path, payloads) // a restart before every day
		in := payloads[r.pick(day)].source
		r.done()
		if i == 2 {
			r = newRotation(path, payloads) // and one between clock-in and clock-out
		}
		out := payloads[r.pick(day)].source
		r.done()
		got = append(got, run{day, in, out})
	}

	want := []run{
		{"2026-12-14", "wfh-01.form", "wfh-02.form"},
		{"2026-12-15", "wfo-01.form", "wfo-02.form"},
		{"2026-12-16", "wfh-03.form", "wfh-01.form"},
		{"2026-12-17", "wfo-03.form", "wfo-01.form"},
		{"2026-12-18", "wfh-02.form", "wfh-03.form"},
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("day %d: got %+v, want %+v", i+1, got[i], want[i])
		}
	}
}

func TestRotationEdgeCases(t *testing.T) {
	dir := t.TempDir()

	// Files without a dash, and API_FORM options, are a group each: one
	// payload per day, the same for clock-in and clock-out.
	ps := []payload{{source: "office.form"}, {source: "home.form"}}
	r := newRotation(filepath.Join(dir, "a"), ps)
	if a, b := r.pick("2026-12-14"), r.pick("2026-12-14"); a != 0 || b != 0 {
		t.Errorf("same day picked %d and %d", a, b)
	}
	r.done()
	if c := r.pick("2026-12-15"); c != 1 {
		t.Errorf("next day picked %d, want 1", c)
	}
	if g := groupName(payload{}, 2); g != "option 3" {
		t.Errorf("groupName for API_FORM option = %q", g)
	}

	// An old state file (a plain number) or a group that no longer exists
	// must not break startup.
	old := filepath.Join(dir, "old")
	os.WriteFile(old, []byte("4"), 0o644)
	if i := newRotation(old, ps).pick("2026-12-14"); i != 0 {
		t.Errorf("old state file: picked %d, want 0", i)
	}
	big := filepath.Join(dir, "big")
	os.WriteFile(big, []byte(`{"day":"2026-12-13","group":7,"next":{"gone":3}}`), 0o644)
	if i := newRotation(big, ps).pick("2026-12-14"); i < 0 || i >= len(ps) {
		t.Errorf("out-of-range state: picked %d", i)
	}

	// A single payload writes no state file.
	one := filepath.Join(dir, "one")
	r = newRotation(one, []payload{{}})
	r.pick("2026-12-14")
	r.done()
	if _, err := os.Stat(one); err == nil {
		t.Error("state file written for a single payload")
	}
}

// Builds a small payload folder in a temp dir, runs it against a test server
// four times, and checks that the payloads rotate 01 -> 02 -> 03 -> 01 with
// their photos.
func TestExampleRotationFolder(t *testing.T) {
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "photos"), 0o755)
	for i, area := range []string{"Office", "Home", "Client"} {
		n := fmt.Sprint(i + 1)
		os.WriteFile(filepath.Join(dir, "photos", "p-"+n+".jpg"), []byte("jpg"), 0o600)
		form := "# comment\nphoto=@photos/p-" + n + ".jpg\nlatitude=-6." + n + "\nlongitude=106." + n + "\narea=" + area + "; Jakarta\n"
		os.WriteFile(filepath.Join(dir, "0"+n+".form"), []byte(form), 0o600)
	}

	type got struct{ lat, lng, area, photo string }
	var received []got
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_, hdr, err := r.FormFile("photo")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if hdr.Header.Get("Content-Type") != "image/jpeg" {
			http.Error(w, "bad photo type", http.StatusBadRequest)
			return
		}
		received = append(received, got{r.FormValue("latitude"), r.FormValue("longitude"), r.FormValue("area"), hdr.Filename})
	}))
	defer srv.Close()

	t.Setenv("API_URL", srv.URL)
	t.Setenv("PAYLOAD_DIR", dir)
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.method != "POST" || len(cfg.payloads) != 3 {
		t.Fatalf("method=%s payloads=%d", cfg.method, len(cfg.payloads))
	}

	// 01.form, 02.form, 03.form have no dash, so each is its own group and
	// one run per day walks through them in order.
	rot := newRotation(filepath.Join(t.TempDir(), "state"), cfg.payloads)
	for _, day := range []string{"2026-12-14", "2026-12-15", "2026-12-16", "2026-12-17"} {
		if err := call(context.Background(), srv.Client(), cfg, cfg.payloads[rot.pick(day)], target{url: cfg.url}); err != nil {
			t.Fatal(err)
		}
		rot.done()
	}

	want := []got{
		{"-6.1", "106.1", "Office; Jakarta", "p-1.jpg"},
		{"-6.2", "106.2", "Home; Jakarta", "p-2.jpg"},
		{"-6.3", "106.3", "Client; Jakarta", "p-3.jpg"},
		{"-6.1", "106.1", "Office; Jakarta", "p-1.jpg"},
	}
	if len(received) != len(want) {
		t.Fatalf("received %d requests, want %d", len(received), len(want))
	}
	for i := range want {
		if received[i] != want[i] {
			t.Errorf("run %d: got %+v, want %+v", i+1, received[i], want[i])
		}
	}
}

func TestPayloadDirErrors(t *testing.T) {
	t.Setenv("API_URL", "http://example.invalid")

	t.Setenv("PAYLOAD_DIR", t.TempDir())
	if _, err := loadConfig(); err == nil {
		t.Error("expected error for folder with no .form files")
	}

	t.Setenv("PAYLOAD_DIR", "examples/sample")
	t.Setenv("API_FORM", "a=1")
	if _, err := loadConfig(); err == nil {
		t.Error("expected error when PAYLOAD_DIR and API_FORM are both set")
	}

	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "01.form"), []byte("photo=@missing.jpg\n"), 0o600)
	t.Setenv("API_FORM", "")
	t.Setenv("PAYLOAD_DIR", dir)
	if _, err := loadConfig(); err == nil {
		t.Error("expected error for missing photo")
	}
}

func TestNextRunSkips(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Jakarta")
	dates, err := parseSkipDates("2026-12-25, 2026-12-29..2026-12-31")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config{loc: loc, times: []clock{{hour: 8, min: 0}}, weekdaysOnly: true, skipDates: dates}

	cases := []struct{ now, want string }{
		// Thu 24 Dec 09:00 -> Fri 25 is a holiday, Sat/Sun weekend -> Mon 28
		{"2026-12-24 09:00", "2026-12-28 08:00"},
		// Mon 28 Dec 09:00 -> Tue 29..Thu 31 leave -> Fri 1 Jan
		{"2026-12-28 09:00", "2027-01-01 08:00"},
		// Tue 22 Dec 09:00 -> Wed 23
		{"2026-12-22 09:00", "2026-12-23 08:00"},
		// Fri 1 Jan 09:00 -> weekend -> Mon 4
		{"2027-01-01 09:00", "2027-01-04 08:00"},
	}
	for _, c := range cases {
		now, _ := time.ParseInLocation("2006-01-02 15:04", c.now, loc)
		if got := nextRun(now, cfg).Format("2006-01-02 15:04"); got != c.want {
			t.Errorf("nextRun(%s) = %s, want %s", c.now, got, c.want)
		}
	}
}

func TestSkipParsing(t *testing.T) {
	for _, bad := range []string{"2026-13-01", "25-12-2026", "2026-12-31..2026-12-01"} {
		if _, err := parseSkipDates(bad); err == nil {
			t.Errorf("parseSkipDates(%q): expected error", bad)
		}
	}
}

func TestJitterOffset(t *testing.T) {
	if got := jitterOffset(0); got != 0 {
		t.Errorf("jitterOffset(0) = %s", got)
	}
	j := 30 * time.Minute
	var sawEarly, sawLate bool
	for i := 0; i < 10000; i++ {
		off := jitterOffset(j)
		if off < -j || off > j {
			t.Fatalf("offset %s outside ±%s", off, j)
		}
		if off%time.Second != 0 {
			t.Fatalf("offset %s not whole seconds", off)
		}
		sawEarly = sawEarly || off < -20*time.Minute
		sawLate = sawLate || off > 20*time.Minute
	}
	if !sawEarly || !sawLate {
		t.Errorf("offsets don't spread across the window: early=%v late=%v", sawEarly, sawLate)
	}
}

func TestJitterConfig(t *testing.T) {
	t.Setenv("API_URL", "http://example.invalid")
	t.Setenv("JITTER", "30m")
	cfg, err := loadConfig()
	if err != nil || cfg.jitter != 30*time.Minute {
		t.Fatalf("jitter=%s err=%v", cfg.jitter, err)
	}
	for _, bad := range []string{"30", "-5m", "13h", "abc"} {
		t.Setenv("JITTER", bad)
		if _, err := loadConfig(); err == nil {
			t.Errorf("JITTER=%q: expected error", bad)
		}
	}
}
