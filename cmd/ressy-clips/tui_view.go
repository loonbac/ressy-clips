package main

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// Estilo inspirado en la TUI de Grok Build (xai-org/grok-build): pantalla
// completa, monocromo con un acento, header con estado, panel con borde
// y footer con contexto a la derecha (sin prompt: esto no es un agente).
var (
	grokAccent    = lipgloss.NewStyle().Foreground(lipgloss.Color("#3fb950"))
	grokText      = lipgloss.NewStyle().Foreground(lipgloss.Color("#e6edf3"))
	grokDim       = lipgloss.NewStyle().Foreground(lipgloss.Color("#8b949e"))
	grokBorderCol = lipgloss.Color("#30363d")
	grokSelected  = lipgloss.NewStyle().Bold(true).Background(lipgloss.Color("#21262d")).Foreground(lipgloss.Color("#e6edf3"))
	grokPanel     = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(grokBorderCol).Padding(0, 1)
)

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

func padRight(s string, width int) string {
	if n := lipgloss.Width(s); n < width {
		return s + strings.Repeat(" ", width-n)
	}
	return s
}

func (m *tuiModel) View() string {
	w := m.width
	if w < 60 {
		w = 80
	}
	inner := w - 6
	if inner < 30 {
		inner = 30
	}
	box := func(content string) string { return grokPanel.Render(content) }

	// Recuadro 1: marca, contexto y estado animado.
	left := grokAccent.Render("● ") + grokText.Bold(true).Render("ressy-clips")
	right := grokDim.Render(fmt.Sprintf("1080p60 · retención %d min", m.cfg.RetentionMinutes))
	gap := inner - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 2 {
		gap = 2
	}
	state := grokDim.Render("detenido")
	if m.running {
		state = grokAccent.Render(spinnerFrames[m.frame%len(spinnerFrames)]) + " " + grokText.Render("daemon corriendo")
	}
	statusLine := state + grokDim.Render("  clips: "+truncate(m.cfg.ClipsDir, 34)+"  whisper: "+m.modelState())
	header := box(padRight(left+strings.Repeat(" ", gap)+right, inner) + "\n" + padRight(statusLine, inner))

	// Recuadro 2: ajustes.
	var rows []string
	for i := 0; i < fieldCount; i++ {
		label := fieldLabel(i)
		value := m.fieldValue(i)
		if i == m.idx {
			plain := fmt.Sprintf("› %s: %s", label, value)
			rows = append(rows, grokSelected.Render(padRight(plain, inner)))
		} else {
			rows = append(rows, padRight(grokDim.Render("  "+label+": ")+grokText.Render(value), inner))
		}
	}
	settings := box(strings.Join(rows, "\n"))

	// Recuadro 3: registro reciente del daemon.
	m.mu.Lock()
	logs := append([]string(nil), m.logs...)
	m.mu.Unlock()
	var logLines []string
	logLines = append(logLines, grokDim.Render("REGISTRO"))
	if len(logs) == 0 {
		logLines = append(logLines, grokDim.Render("  (sin líneas todavía)"))
	}
	for _, line := range logs[max(0, len(logs)-4):] {
		logLines = append(logLines, grokDim.Render("  "+truncate(line, inner)))
	}
	registro := box(strings.Join(logLines, "\n"))

	// Recuadro 4: estado + atajos.
	keys := grokDim.Render("↑↓ navegar · ←→ ajustar · Enter editar · s aplicar · q salir")
	ctx := grokDim.Render("ressy-clips · 1080p60")
	gap = inner - lipgloss.Width(keys) - lipgloss.Width(ctx)
	if gap < 2 {
		gap = 2
	}
	footer := box(padRight(grokText.Render(m.status), inner) + "\n" + keys + strings.Repeat(" ", gap) + ctx)

	return header + "\n" + settings + "\n" + registro + "\n" + footer + "\n"
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n < 4 {
		return string(r[:n])
	}
	return string(r[:n-1]) + "…"
}
