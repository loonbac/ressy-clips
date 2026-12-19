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
	base := m.renderMain()
	if !m.browsing {
		return base
	}
	w := m.width
	if w < 60 {
		w = 80
	}
	return overlayCenter(base, m.browserView(w), w)
}

func (m *tuiModel) renderMain() string {
	w := m.width
	if w < 60 {
		w = 80
	}
	h := m.height
	if h < 18 {
		h = 24
	}
	inner := w - 6
	if inner < 30 {
		inner = 30
	}

	// Header (ancho completo): marca/contexto + estado animado.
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
	header := grokPanel.Render(padRight(left+strings.Repeat(" ", gap)+right, inner) + "\n" + padRight(statusLine, inner))

	// Footer (ancho completo): estado + atajos/contexto.
	ctx := grokDim.Render("ressy-clips · 1080p60")
	keys := grokDim.Render(truncate("↑↓ navegar · ←→ ajustar · Espacio oír volumen · s aplicar · q salir", max(10, inner-lipgloss.Width(ctx)-2)))
	gap = inner - lipgloss.Width(keys) - lipgloss.Width(ctx)
	if gap < 2 {
		gap = 2
	}
	footer := grokPanel.Render(padRight(grokText.Render(m.status), inner) + "\n" + keys + strings.Repeat(" ", gap) + ctx)

	// Alto útil del medio: pantalla menos header(4) + footer(4) + 2 separadores.
	middleH := h - 10
	if middleH < 8 {
		middleH = 8
	}
	contentH := middleH - 2 // líneas dentro de los paneles (sin bordes)

	var middle string
	if w < 72 {
		// Terminal angosta: una columna apilada, también a todo el ancho.
		var rows []string
		for i := 0; i < fieldCount; i++ {
			rows = append(rows, m.renderRow(i, inner))
		}
		for len(rows) < contentH-6 {
			rows = append(rows, "")
		}
		var logLines []string
		logLines = append(logLines, grokDim.Render("REGISTRO"))
		for _, line := range m.recentLogs(contentH - 8) {
			logLines = append(logLines, grokDim.Render("  "+truncate(line, inner)))
		}
		for len(logLines) < contentH {
			logLines = append(logLines, "")
		}
		middle = grokPanel.Render(strings.Join(rows, "\n")) + "\n" + grokPanel.Render(strings.Join(logLines, "\n"))
		return header + "\n" + middle + "\n" + footer + "\n"
	}

	// Dos columnas: ajustes a la izquierda, registro a la derecha.
	leftOuter := w * 55 / 100
	rightOuter := w - leftOuter - 3 // 2 de borde/margen + 1 de separación
	leftInner := leftOuter - 4
	rightInner := rightOuter - 4
	if leftInner < 20 {
		leftInner = 20
	}
	if rightInner < 20 {
		rightInner = 20
	}
	var leftRows []string
	for i := 0; i < fieldCount; i++ {
		leftRows = append(leftRows, m.renderRow(i, leftInner))
	}
	for len(leftRows) < contentH {
		leftRows = append(leftRows, "")
	}
	leftPanel := grokPanel.Render(strings.Join(leftRows, "\n"))

	var logLines []string
	logLines = append(logLines, grokDim.Render("REGISTRO"))
	for _, line := range m.recentLogs(contentH - 1) {
		logLines = append(logLines, grokDim.Render("  "+truncate(line, rightInner)))
	}
	for len(logLines) < contentH {
		logLines = append(logLines, "")
	}
	rightPanel := grokPanel.Render(strings.Join(logLines, "\n"))

	middle = lipgloss.JoinHorizontal(lipgloss.Top, leftPanel, " ", rightPanel)
	return header + "\n" + middle + "\n" + footer + "\n"
}

func (m *tuiModel) renderRow(i int, inner int) string {
	label := fieldLabel(i)
	value := m.fieldValue(i)
	if i == m.idx {
		plain := truncate(fmt.Sprintf("› %s: %s", label, value), inner)
		return grokSelected.Render(padRight(plain, inner))
	}
	plain := truncate(fmt.Sprintf("  %s: %s", label, value), inner)
	return padRight(grokText.Render(plain), inner)
}

func (m *tuiModel) recentLogs(max int) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if max < 0 {
		max = 0
	}
	if len(m.logs) <= max {
		return append([]string(nil), m.logs...)
	}
	return append([]string(nil), m.logs[len(m.logs)-max:]...)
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
