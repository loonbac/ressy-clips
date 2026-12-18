package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "config.json")
	cfg := Defaults()
	cfg.Framerate = 60
	cfg.DriveRemote = "drive"
	cfg.DrivePath = "clips"
	if err := cfg.Save(path); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.DriveRemote != "drive" || got.DrivePath != "clips" || got.Framerate != 60 {
		t.Fatalf("round trip distinto: %+v", got)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("quedó el temporal de guardado atómico")
	}
}

func TestLoadMissingReturnsDefaults(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "nope.json"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Framerate != 60 || cfg.RetentionMinutes != 5 {
		t.Fatalf("defaults inesperados: %+v", cfg)
	}
	if want := filepath.Join("Videos", "Ressy-Clips"); !strings.HasSuffix(cfg.ClipsDir, want) {
		t.Fatalf("ClipsDir = %q, quiero sufijo %q", cfg.ClipsDir, want)
	}
}

func TestValidateRejectsZeroRetention(t *testing.T) {
	cfg := Defaults()
	cfg.RetentionMinutes = 0
	if err := cfg.Validate(); err == nil {
		t.Fatal("retención 0 debe rechazarse (la poda borraría todo)")
	}
}
