package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseAuthorizeToken(t *testing.T) {
	out := "log line\nPlease open url\n{\"access_token\":\"a\",\"refresh_token\":\"r\",\"expiry\":\"2026-01-01T00:00:00Z\"}\ndone\n"
	token, err := parseAuthorizeToken(out)
	if err != nil {
		t.Fatal(err)
	}
	section := buildRemoteSection(token)
	for _, want := range []string{"[drive]", "type = drive", "scope = drive", "\"access_token\":\"a\"", "\"refresh_token\":\"r\""} {
		if !contains(section, want) {
			t.Fatalf("sección sin %q:\n%s", want, section)
		}
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestConfigPathFromArgsDoubleDash(t *testing.T) {
	if got := configPathFromArgs([]string{"--config", "/tmp/x.json"}); got != "/tmp/x.json" {
		t.Fatalf("--config separado: %q", got)
	}
	if got := configPathFromArgs([]string{"--config=/tmp/y.json"}); got != "/tmp/y.json" {
		t.Fatalf("--config=: %q", got)
	}
	if got := configPathFromArgs([]string{"-config", "/tmp/z.json"}); got != "/tmp/z.json" {
		t.Fatalf("-config: %q", got)
	}
}

func TestRemoteExistsAndAppend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rclone.conf")
	if remoteExists(path, "drive") {
		t.Fatal("sin archivo no debe existir remoto")
	}
	if err := appendRemoteSection(path, buildRemoteSection("{}")); err != nil {
		t.Fatal(err)
	}
	if !remoteExists(path, "drive") {
		t.Fatal("el remoto recién escrito debe existir")
	}
	if err := appendRemoteSection(path, "[otro]\ntype = local\n"); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if !contains(string(data), "[otro]") {
		t.Fatal("append perdió el contenido previo")
	}
}
