package main

import (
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

func TestTUIClipsDirEdit(t *testing.T) {
	m := initialModel(config.Defaults(), "/tmp/c.json", "/bin/ressy-clips")
	m.cfg.ClipsDir = "/home/user/GoogleDrive/Ressy-Clip"
	m.idx = fieldClipsDir
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !m.editing {
		t.Fatal("Enter en ubicación debe abrir edición")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.cfg.ClipsDir != "/home/user/GoogleDrive/Ressy-Clips" {
		t.Fatalf("ubicación = %q", m.cfg.ClipsDir)
	}
}

func TestViewGrokStyleWithSpinner(t *testing.T) {
	m := initialModel(config.Defaults(), "/tmp/c.json", "/bin/ressy-clips")
	m.running = true
	m.frame = 0
	view := m.View()
	for _, want := range []string{"ressy-clips", "⠋", "Ubicación de los clips", "1080p60"} {
		if !strings.Contains(view, want) {
			t.Fatalf("view sin %q:\n%s", want, view)
		}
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
