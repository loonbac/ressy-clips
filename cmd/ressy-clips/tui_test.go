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

func TestTUIRemoteCycleAndFolderEdit(t *testing.T) {
	m := initialModel(config.Defaults(), "/tmp/c.json", "/bin/ressy-clips")
	m.remotes = []string{"drive", "local"}
	m.idx = fieldDriveRemote
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	if m.cfg.DriveRemote != "drive" {
		t.Fatalf("remoto = %q, quiero drive", m.cfg.DriveRemote)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	if m.cfg.DriveRemote != "local" {
		t.Fatalf("remoto = %q, quiero local", m.cfg.DriveRemote)
	}
	m.cfg.DrivePath = "micarpet"
	m.idx = fieldDriveFolder
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !m.editing {
		t.Fatal("Enter en carpeta debe abrir edición")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.cfg.DrivePath != "micarpeta" {
		t.Fatalf("carpeta = %q, quiero micarpeta", m.cfg.DrivePath)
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
