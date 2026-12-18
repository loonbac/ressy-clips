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
	var b strings.Builder

	// Header: marca a la izquierda, contexto a la derecha (estilo Grok).
	left := grokAccent.Render("● ") + grokText.Bold(true).Render("ressy-clips")
	right := grokDim.Render(fmt.Sprintf("1080p60 · retención %d min", m.cfg.RetentionMinutes))
	gap := w - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 2 {
		gap = 2
	}
	b.WriteString(left + strings.Repeat(" ", gap) + right + "\n")

	// Estado animado: spinner braille mientras el daemon corre.
	state := grokDim.Render("detenido")
	if m.running {
		state = grokAccent.Render(spinnerFrames[m.frame%len(spinnerFrames)]) + " " + grokText.Render("daemon corriendo")
	}
	fmt.Fprintf(&b, "%s  %s  %s\n\n", state, grokDim.Render("clips: "+m.cfg.ClipsDir), grokDim.Render("whisper: "+m.modelState()))

	// Panel de ajustes.
	inner := w - 6
	if inner < 30 {
		inner = 30
	}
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
	b.WriteString(grokPanel.Render(strings.Join(rows, "\n")) + "\n\n")

	// Registro reciente del daemon (scrollback breve, como el de Grok).
	b.WriteString(grokDim.Render("REGISTRO") + "\n")
	m.mu.Lock()
	logs := append([]string(nil), m.logs...)
	m.mu.Unlock()
	if len(logs) == 0 {
		b.WriteString(grokDim.Render("  (sin líneas todavía)") + "\n")
	}
	for _, line := range logs[max(0, len(logs)-4):] {
		b.WriteString(grokDim.Render("  "+truncate(line, w-2)) + "\n")
	}
	b.WriteString("\n" + grokText.Render(m.status) + "\n")

	// Footer: atajos a la izquierda, contexto a la derecha.
	keys := grokDim.Render("↑↓ navegar · ←→ ajustar · Enter editar · s guardar y aplicar · q salir")
	ctx := grokDim.Render("ressy-clips · 1080p60")
	gap = w - lipgloss.Width(keys) - lipgloss.Width(ctx)
	if gap < 2 {
		gap = 2
	}
	b.WriteString(keys + strings.Repeat(" ", gap) + ctx + "\n")
	return b.String()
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
