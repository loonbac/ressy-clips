package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/loonbac/ressy-clips/internal/config"
	"github.com/loonbac/ressy-clips/internal/feedback"
)

// daemonArgs traduce la configuración a los flags del proceso daemon hijo.
func daemonArgs(cfg config.Config, cfgPath string) []string {
	args := []string{"-config", cfgPath,
		"-recorder-bin", cfg.RecorderBin, "-ffmpeg-bin", cfg.FFmpegBin, "-ffprobe-bin", cfg.FFProbeBin,
		"-niri-bin", cfg.NiriBin, "-output", cfg.Output, "-monitor", cfg.MonitorSource, "-mic", cfg.MicSource,
		"-clips-dir", cfg.ClipsDir, "-segments-dir", cfg.SegmentsDir,
		"-retention-minutes", strconv.Itoa(cfg.RetentionMinutes),
		"-segment-seconds", strconv.Itoa(cfg.SegmentSeconds),
		"-framerate", strconv.Itoa(cfg.Framerate), "-bitrate-mbps", strconv.Itoa(cfg.BitrateMbps),
		"-max-clip-seconds", strconv.Itoa(cfg.MaxClipSeconds), "-default-clip-seconds", strconv.Itoa(cfg.DefaultClipSeconds),
		"-whisper-bin", cfg.WhisperBin, "-whisper-model", cfg.WhisperModel,
		"-sound-volume", strconv.Itoa(cfg.SoundVolume)}
	if cfg.NoVoice {
		args = append(args, "-no-voice")
	}
	if cfg.NoFeedback {
		args = append(args, "-no-feedback")
	}
	if cfg.NoDamage {
		args = append(args, "-no-damage")
	}
	return args
}

type tickMsg struct{}

type previewDoneMsg struct {
	volume int
	err    error
}

type logMsg struct {
	text string
	gen  int
}
type tuiModel struct {
	cfg      config.Config
	cfgPath  string
	selfPath string
	idx      int
	status   string
	width    int
	height   int

	mu            sync.Mutex
	logs          []string
	logsCh        chan logMsg
	child         *exec.Cmd
	childDone     chan error
	running       bool
	generation    int
	frame         int
	browsing      bool
	browsePath    string
	browseEntries []string
	browseIdx     int
}

func initialModel(cfg config.Config, cfgPath, selfPath string) *tuiModel {
	return &tuiModel{cfg: cfg, cfgPath: cfgPath, selfPath: selfPath, logsCh: make(chan logMsg, 100), status: "daemon iniciando…"}
}

func (m *tuiModel) Init() tea.Cmd {
	m.startChild()
	return tea.Batch(m.waitLog(), tickCmd())
}

func tickCmd() tea.Cmd {
	return tea.Tick(120*time.Millisecond, func(time.Time) tea.Msg { return tickMsg{} })
}

func (m *tuiModel) waitLog() tea.Cmd {
	return func() tea.Msg {
		line, ok := <-m.logsCh
		if !ok {
			return nil
		}
		return line
	}
}

func (m *tuiModel) startChild() {
	m.generation++
	gen := m.generation
	args := daemonArgs(m.cfg, m.cfgPath)
	cmd := exec.Command(m.selfPath, args...)
	pr, pw, err := os.Pipe()
	if err != nil {
		m.status = "no se pudo crear la pipe del daemon: " + err.Error()
		return
	}
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		pr.Close()
		pw.Close()
		m.status = "no se pudo arrancar el daemon: " + err.Error()
		return
	}
	pw.Close()
	m.child = cmd
	m.running = true
	m.childDone = make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64*1024), 64*1024)
		for sc.Scan() {
			m.logsCh <- logMsg{text: sc.Text(), gen: gen}
		}
		m.childDone <- cmd.Wait()
		m.logsCh <- logMsg{text: "\x00daemon-detenido", gen: gen}
	}()
	m.status = "daemon corriendo · guardado con s"
}

func (m *tuiModel) stopChild() {
	if m.child == nil || m.child.Process == nil {
		return
	}
	m.child.Process.Signal(os.Interrupt)
	select {
	case <-m.childDone:
	case <-time.After(8 * time.Second):
		m.child.Process.Kill()
		<-m.childDone
	}
	m.child = nil
	m.running = false
	// El reader encola el sentinel de salida DESPUÉS de señalar childDone:
	// drenarlo aquí evita que llegue tras rearrancar y marque detenido al
	// hijo nuevo (y que su consumo de logs se corte).
	drained := false
	for !drained {
		select {
		case line := <-m.logsCh:
			if line.text == "\x00daemon-detenido" {
				drained = true
			}
		case <-time.After(2 * time.Second):
			drained = true
		}
	}
}

func (m *tuiModel) restartChild() {
	m.stopChild()
	m.startChild()
}

const (
	fieldClipsDir = iota
	fieldVolume
	fieldRetention
	fieldDefaultClip
	fieldVoice
	fieldFeedback
	fieldNoDamage
	fieldCount
)

func toggle(b bool) string {
	if b {
		return "sí"
	}
	return "no"
}

func (m *tuiModel) clipsState() string {
	return m.cfg.ClipsDir
}

func (m *tuiModel) modelState() string {
	path := m.cfg.WhisperModel
	if path == "" {
		return "auto-descarga"
	}
	if _, err := os.Stat(path); err == nil {
		return "listo"
	}
	return "auto-descarga"
}

func (m *tuiModel) fieldValue(i int) string {
	switch i {
	case fieldClipsDir:
		return m.cfg.ClipsDir
	case fieldVolume:
		return fmt.Sprintf("%d%%", m.cfg.SoundVolume)
	case fieldRetention:
		return fmt.Sprintf("%d min", m.cfg.RetentionMinutes)
	case fieldDefaultClip:
		return fmt.Sprintf("%d s", m.cfg.DefaultClipSeconds)
	case fieldVoice:
		return toggle(!m.cfg.NoVoice)
	case fieldFeedback:
		return toggle(!m.cfg.NoFeedback)
	case fieldNoDamage:
		return toggle(m.cfg.NoDamage)
	}
	return ""
}

func fieldLabel(i int) string {
	return []string{
		"Ubicación de los clips (Enter para explorar)",
		"Volumen del sonido (Espacio para oír)",
		"Retención de captura",
		"Clip por defecto",
		"Voz activada",
		"Avisos y sonido",
		"Captura continua (sin daño)",
	}[i]
}

func (m *tuiModel) adjust(delta int) {
	switch m.idx {
	case fieldVolume:
		m.cfg.SoundVolume = clamp(m.cfg.SoundVolume+delta*5, 0, 100)
		// El volumen se guarda al instante: el daemon (hijo o servicio) lo
		// recarga en vivo sin esperar a guardar con s.
		if err := m.cfg.Save(m.cfgPath); err != nil {
			m.status = "error guardando volumen: " + err.Error()
		} else {
			m.status = fmt.Sprintf("volumen %d%% (guardado)", m.cfg.SoundVolume)
		}
	case fieldRetention:
		m.cfg.RetentionMinutes = clamp(m.cfg.RetentionMinutes+delta, 1, 120)
	case fieldDefaultClip:
		m.cfg.DefaultClipSeconds = clamp(m.cfg.DefaultClipSeconds+delta*5, 5, 300)
	case fieldVoice:
		m.cfg.NoVoice = !m.cfg.NoVoice
	case fieldFeedback:
		m.cfg.NoFeedback = !m.cfg.NoFeedback
	case fieldNoDamage:
		m.cfg.NoDamage = !m.cfg.NoDamage
	}
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func (m *tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tickMsg:
		m.frame++
		return m, tickCmd()
	case previewDoneMsg:
		if msg.err != nil {
			m.status = "error al reproducir el sonido: " + msg.err.Error()
		} else {
			m.status = fmt.Sprintf("sonando a %d%%", msg.volume)
		}
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
	case logMsg:
		if msg.gen != m.generation {
			return m, m.waitLog() // línea de un hijo anterior (p. ej. tras rearrancar): descartar
		}
		line := msg.text
		if line == "\x00daemon-detenido" {
			m.running = false
			m.status = "daemon detenido: guarda con s para rearrancar"
			return m, nil // ya no hay hijo que leer; el siguiente waitLog nace al rearrancar con s
		}
		m.mu.Lock()
		m.logs = append(m.logs, line)
		if len(m.logs) > 50 {
			m.logs = m.logs[len(m.logs)-50:]
		}
		m.mu.Unlock()
		return m, m.waitLog()
	case tea.KeyMsg:
		if m.browsing {
			return m.handleBrowseKey(msg)
		}
		switch msg.String() {
		case "q", "ctrl+c":
			m.stopChild()
			return m, tea.Quit
		case "up", "k":
			m.idx = (m.idx + fieldCount - 1) % fieldCount
		case "down", "j":
			m.idx = (m.idx + 1) % fieldCount
		case "left", "h":
			m.adjust(-1)
		case "right", "l":
			m.adjust(1)
		case " ":
			if m.idx == fieldVolume {
				return m, m.previewCmd()
			}
		case "enter":
			if m.idx == fieldVolume {
				return m, m.previewCmd()
			}
			if m.idx == fieldClipsDir {
				m.openBrowser()
			} else {
				m.adjust(1)
			}
		case "s":
			if err := m.cfg.Save(m.cfgPath); err != nil {
				m.status = "error guardando: " + err.Error()
				return m, nil
			}
			m.restartChild()
			m.status = "guardado y aplicado"
			return m, m.waitLog()
		}
	}
	return m, nil
}

var (
	tuiTitle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("205"))
	tuiDim    = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	tuiCursor = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("205"))
	tuiOK     = lipgloss.NewStyle().Foreground(lipgloss.Color("82"))
	tuiWarn   = lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
)

// listDirs devuelve las entradas navegables de un directorio: "." (usar esta
// carpeta), ".." (subir) y los subdirectorios en orden alfabético.
func listDirs(path string) ([]string, error) {
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	names := []string{"."}
	if filepath.Dir(path) != path {
		names = append(names, "..")
	}
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names[1:])
	// "." y ".." quedan primero: reordenar solo los nombres reales ya aplicado.
	return names, nil
}

func (m *tuiModel) openBrowser() {
	start := m.cfg.ClipsDir
	if info, err := os.Stat(start); err != nil || !info.IsDir() {
		home, _ := os.UserHomeDir()
		start = home
	}
	if abs, err := filepath.Abs(start); err == nil {
		start = abs
	}
	entries, err := listDirs(start)
	if err != nil {
		m.status = "no se pudo abrir " + start + ": " + err.Error()
		return
	}
	m.browsePath = start
	m.browseEntries = entries
	m.browseIdx = 0
	m.browsing = true
}

func (m *tuiModel) reloadBrowse() {
	entries, err := listDirs(m.browsePath)
	if err != nil {
		m.status = "no se pudo abrir " + m.browsePath + ": " + err.Error()
		return
	}
	m.browseEntries = entries
	m.browseIdx = 0
}

func (m *tuiModel) confirmBrowse() {
	m.cfg.ClipsDir = m.browsePath
	m.browsing = false
	m.status = "ubicación de clips: " + m.cfg.ClipsDir + " · s para aplicar"
}

func (m *tuiModel) handleBrowseKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		m.stopChild()
		return m, tea.Quit
	case "esc":
		m.browsing = false
	case "up", "k":
		if m.browseIdx > 0 {
			m.browseIdx--
		}
	case "down", "j":
		if m.browseIdx < len(m.browseEntries)-1 {
			m.browseIdx++
		}
	case "s":
		m.confirmBrowse()
	case "enter":
		if m.browseIdx >= len(m.browseEntries) {
			return m, nil
		}
		entry := m.browseEntries[m.browseIdx]
		switch entry {
		case ".":
			m.confirmBrowse()
		case "..":
			m.browsePath = filepath.Dir(m.browsePath)
			m.reloadBrowse()
		default:
			m.browsePath = filepath.Join(m.browsePath, entry)
			m.reloadBrowse()
		}
	}
	return m, nil
}

func (m *tuiModel) browserView(w int) string {
	boxW := w - 8
	if boxW > 72 {
		boxW = 72
	}
	if boxW < 30 {
		boxW = 30
	}
	inner := boxW - 4
	var lines []string
	lines = append(lines, grokText.Bold(true).Render("Selecciona carpeta de clips"))
	lines = append(lines, grokDim.Render(truncate(m.browsePath, inner)))
	lines = append(lines, "")
	start := 0
	if m.browseIdx > 6 {
		start = m.browseIdx - 6
	}
	end := start + 10
	if end > len(m.browseEntries) {
		end = len(m.browseEntries)
	}
	for i := start; i < end; i++ {
		name := m.browseEntries[i]
		label := name + "/"
		if name == "." {
			label = "· usar esta carpeta"
		}
		if name == ".." {
			label = "· subir un nivel"
		}
		if i == m.browseIdx {
			lines = append(lines, grokSelected.Render(padRight("› "+label, inner)))
		} else {
			lines = append(lines, padRight("  "+label, inner))
		}
	}
	for len(lines) < 13 {
		lines = append(lines, "")
	}
	lines = append(lines, grokDim.Render("↑↓ navegar · Enter abrir carpeta · s usar esta carpeta · Esc cancelar"))
	return grokPanel.Render(strings.Join(lines, "\n"))
}

// overlayCenter pinta el modal centrado sobre la vista base, tapando las
// líneas centrales que quedan detrás de su recuadro.
func overlayCenter(base, modal string, w int) string {
	baseLines := strings.Split(base, "\n")
	modalLines := strings.Split(modal, "\n")
	start := (len(baseLines) - len(modalLines)) / 2
	if start < 0 {
		start = 0
	}
	for i, ml := range modalLines {
		if start+i < len(baseLines) {
			pad := (w - lipgloss.Width(ml)) / 2
			if pad < 0 {
				pad = 0
			}
			baseLines[start+i] = strings.Repeat(" ", pad) + ml
		}
	}
	return strings.Join(baseLines, "\n")
}

// previewCmd reproduce el sonido de clip al volumen configurado, para oírlo
// desde la TUI sin esperar a que salga un clip de verdad.
func (m *tuiModel) previewCmd() tea.Cmd {
	volume := m.cfg.SoundVolume
	ffmpegBin := m.cfg.FFmpegBin
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := feedback.Beep(ctx, ffmpegBin, feedback.Success, volume)
		return previewDoneMsg{volume: volume, err: err}
	}
}

func runTUI() int {
	cfgPath := configPathFromArgs(os.Args[1:])
	cfg, err := config.Load(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "configuración: %v\n", err)
		return 1
	}
	selfPath, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "localizar el binario: %v\n", err)
		return 1
	}
	p := tea.NewProgram(initialModel(cfg, cfgPath, selfPath), tea.WithAltScreen())
	if _, err := p.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "TUI: %v\n", err)
		return 1
	}
	return 0
}
