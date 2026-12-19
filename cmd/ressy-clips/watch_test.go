package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/loonbac/ressy-clips/internal/config"
)

func TestWatchConfigAppliesVolumeLive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "config.json")
	cfg := config.Defaults()
	cfg.SoundVolume = 80
	if err := cfg.Save(path); err != nil {
		t.Fatal(err)
	}
	live := &liveValues{}
	live.volume.Store(80)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stat, _ := os.Stat(path)
	go watchConfig(ctx, path, live, stat.ModTime(), stat.Size())

	cfg.SoundVolume = 42
	if err := cfg.Save(path); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if live.volume.Load() == 42 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("volumen en vivo no aplicado: %d", live.volume.Load())
}

func TestWatchConfigKeepsPreviousOnInvalid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := config.Defaults()
	cfg.SoundVolume = 80
	if err := cfg.Save(path); err != nil {
		t.Fatal(err)
	}
	live := &liveValues{}
	live.volume.Store(80)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stat, _ := os.Stat(path)
	go watchConfig(ctx, path, live, stat.ModTime(), stat.Size())

	// Escribir JSON inválido: el watcher debe conservar el valor anterior.
	if err := os.WriteFile(path, []byte("{roto"), 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)
	if live.volume.Load() != 80 {
		t.Fatalf("con config inválida el volumen cambió a %d", live.volume.Load())
	}
}
