package main

import (
	"strings"
	"testing"

	"github.com/charmbracelet/bubbletea"

	"github.com/loonbac/ressy-clips/internal/config"
)

func TestDaemonArgsCarriesConfig(t *testing.T) {
	cfg := config.Defaults()
	cfg.DriveRemote = "drive"
	cfg.NoVoice = true
	args := strings.Join(daemonArgs(cfg, "/tmp/c.json"), " ")
	if !strings.Contains(args, "-drive-remote drive") {
		t.Fatalf("args sin drive: %s", args)
	}
	if !strings.Contains(args, "-no-voice") {
		t.Fatalf("args sin -no-voice: %s", args)
	}
	cfg.NoVoice = false
	if strings.Contains(strings.Join(daemonArgs(cfg, "/tmp/c.json"), " "), "-no-voice") {
		t.Fatal("-no-voice no debe aparecer si la voz está activada")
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
