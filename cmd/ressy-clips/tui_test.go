package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbletea"

	"github.com/loonbac/ressy-clips/internal/config"
)

func TestDaemonArgsCarriesConfig(t *testing.T) {
	cfg := config.Defaults()
	cfg.ClipsDir = "/mnt/google-drive/Ressy-Clips"
	cfg.NoVoice = true
	args := strings.Join(daemonArgs(cfg, "/tmp/c.json"), " ")
	if !strings.Contains(args, "-clips-dir /mnt/google-drive/Ressy-Clips") {
		t.Fatalf("args sin clips-dir elegido: %s", args)
	}
	if !strings.Contains(args, "-no-voice") {
		t.Fatalf("args sin -no-voice: %s", args)
	}
	cfg.NoVoice = false
	if strings.Contains(strings.Join(daemonArgs(cfg, "/tmp/c.json"), " "), "-no-voice") {
		t.Fatal("-no-voice no debe aparecer si la voz está activada")
	}
}

func TestBrowserNavigateAndSelect(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "GoogleDrive")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	cfg.ClipsDir = root
	m := initialModel(cfg, "/tmp/c.json", "/bin/ressy-clips")
	m.idx = fieldClipsDir
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !m.browsing {
		t.Fatal("Enter en ubicación debe abrir el explorador")
	}
	if !strings.Contains(m.View(), "Selecciona carpeta de clips") {
		t.Fatalf("la vista abierta no pinta el explorador:\n%s", m.View())
	}
	// Entradas: ".", "..", "GoogleDrive"
	m.browseIdx = 2
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.browsePath != sub || !m.browsing {
		t.Fatalf("navegación a subcarpeta: path=%q browsing=%v", m.browsePath, m.browsing)
	}
	m.browseIdx = 0 // "."
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.browsing || m.cfg.ClipsDir != sub {
		t.Fatalf("confirmar con . debe fijar %q y cerrar: clips=%q browsing=%v", sub, m.cfg.ClipsDir, m.browsing)
	}
}

func TestTUIAdjustRetentionAndToggle(t *testing.T) {
	m := initialModel(config.Defaults(), "/tmp/c.json", "/bin/ressy-clips")
	before := m.cfg.RetentionMinutes
	m.idx = fieldRetention
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	if m.cfg.RetentionMinutes != before+1 {
		t.Fatalf("retención = %d, quiero %d", m.cfg.RetentionMinutes, before+1)
	}
	m.idx = fieldVoice
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	if !m.cfg.NoVoice {
		t.Fatal("fieldVoice debía desactivar la voz")
	}
}

func TestTUIAdjustVolume(t *testing.T) {
	m := initialModel(config.Defaults(), "/tmp/c.json", "/bin/ressy-clips")
	if m.cfg.SoundVolume != 80 {
		t.Fatalf("volumen por defecto = %d, quiero 80", m.cfg.SoundVolume)
	}
	m.idx = fieldVolume
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	if m.cfg.SoundVolume != 85 {
		t.Fatalf("volumen tras Right = %d, quiero 85", m.cfg.SoundVolume)
	}
	for i := 0; i < 20; i++ {
		m.Update(tea.KeyMsg{Type: tea.KeyRight})
	}
	if m.cfg.SoundVolume != 100 {
		t.Fatalf("volumen sin tope: %d", m.cfg.SoundVolume)
	}
}

func TestTUIToggleNoDamage(t *testing.T) {
	m := initialModel(config.Defaults(), "/tmp/c.json", "/bin/ressy-clips")
	if !m.cfg.NoDamage {
		t.Fatal("fieldNoDamage debe venir activado por defecto (captura continua)")
	}
	m.idx = fieldNoDamage
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	if m.cfg.NoDamage {
		t.Fatal("fieldNoDamage debía desactivarse al ajustar")
	}
}
