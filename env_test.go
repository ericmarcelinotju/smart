package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadEnvFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	content := "\ufeff# comment\n" +
		"\n" +
		"T_PLAIN=hello world # trailing comment\n" +
		"export T_EXPORT=yes\n" +
		"T_SINGLE='{\"note\":\"Office\"} || {\"note\":\"WFH\"}'\n" +
		"T_DOUBLE=\"a \\\"quoted\\\" \\\\ value\"\n" +
		"T_HASH=photo=@C:/pics/#1.jpg\n" +
		"T_EMPTY=\n" +
		"T_OVERRIDE=from-file\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	keys := []string{"T_PLAIN", "T_EXPORT", "T_SINGLE", "T_DOUBLE", "T_HASH", "T_EMPTY"}
	for _, k := range keys {
		os.Unsetenv(k)
		t.Cleanup(func() { os.Unsetenv(k) })
	}
	t.Setenv("T_OVERRIDE", "from-env")

	loaded, err := loadEnvFile(path)
	if err != nil || !loaded {
		t.Fatalf("loaded=%v err=%v", loaded, err)
	}

	want := map[string]string{
		"T_PLAIN":    "hello world",
		"T_EXPORT":   "yes",
		"T_SINGLE":   `{"note":"Office"} || {"note":"WFH"}`,
		"T_DOUBLE":   `a "quoted" \ value`,
		"T_HASH":     "photo=@C:/pics/#1.jpg",
		"T_EMPTY":    "",
		"T_OVERRIDE": "from-env",
	}
	for k, v := range want {
		if got := os.Getenv(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
}

func TestLoadEnvFileMissingAndInvalid(t *testing.T) {
	dir := t.TempDir()
	if loaded, err := loadEnvFile(filepath.Join(dir, "nope")); loaded || err != nil {
		t.Errorf("missing file: loaded=%v err=%v", loaded, err)
	}

	bad := filepath.Join(dir, "bad")
	os.WriteFile(bad, []byte("NOT_A_PAIR\n"), 0o600)
	if _, err := loadEnvFile(bad); err == nil {
		t.Error("expected error for line without =")
	}

	os.WriteFile(bad, []byte("T_X='unterminated\n"), 0o600)
	if _, err := loadEnvFile(bad); err == nil {
		t.Error("expected error for unterminated quote")
	}
}
