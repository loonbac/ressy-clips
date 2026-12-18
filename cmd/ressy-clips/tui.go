package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/loonbac/ressy-clips/internal/config"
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
		"-drive-remote", cfg.DriveRemote, "-drive-path", cfg.DrivePath, "-rclone-bin", cfg.RcloneBin}
	if cfg.NoVoice {
		args = append(args, "-no-voice")
	}
	if cfg.NoFeedback {
		args = append(args, "-no-feedback")
	}
	return args
}

type logMsg struct {
	text string
	gen  int
}
type remotesMsg struct{ list []string }

type tuiModel struct {
	cfg      config.Config
	cfgPath  string
	selfPath string
	idx      int
	status   string
	width    int

	mu       sync.Mutex
	logs     []string
	logsCh   chan logMsg
	child    *exec.Cmd
	childDone chan error
	running  bool
	generation int
	remotes  []string
	editing  bool
	editBuf  string
}

func initialModel(cfg config.Config, cfgPath, selfPath string) *tuiModel {
	return &tuiModel{cfg: cfg, cfgPath: cfgPath, selfPath: selfPath, logsCh: make(chan logMsg, 100), status: "daemon iniciando…"}
}

func (m *tuiModel) Init() tea.Cmd {
	m.startChild()
	return tea.Batch(m.waitLog(), m.fetchRemotes())
}

// fetchRemotes lista los remotos rclone que el usuario configuró fuera del
// programa (p. ej. con `rclone config`): la TUI solo elige entre ellos.
func (m *tuiModel) fetchRemotes() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, m.cfg.RcloneBin, "listremotes").Output()
		if err != nil {
			return remotesMsg{nil}
		}
		var list []string
		for _, line := range strings.Split(string(out), "\n") {
			if name := strings.TrimSuffix(strings.TrimSpace(line), ":"); name != "" {
				list = append(list, name)
			}
		}
		return remotesMsg{list}
	}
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
	fieldDriveRemote = iota
	fieldDriveFolder
	fieldRetention
	fieldDefaultClip
	fieldVoice
	fieldFeedback
	fieldCount
)

func toggle(b bool) string {
	if b {
		return "sí"
	}
	return "no"
}

func (m *tuiModel) driveState() string {
	if m.cfg.DriveRemote == "" {
		return "sin configurar (local)"
	}
	return m.cfg.DriveRemote + ":" + m.cfg.DrivePath
}

func (m *tuiModel) modelState() string {
	path := m.cfg.WhisperModel
	if path == "" {
		return "se descarga solo al arrancar"
	}
	if _, err := os.Stat(path); err == nil {
		return "listo"
	}
	return "se descarga solo al arrancar"
}

func (m *tuiModel) fieldValue(i int) string {
	switch i {
	case fieldDriveRemote:
		if m.cfg.DriveRemote == "" {
			return "sin configurar (local)"
		}
		return m.cfg.DriveRemote
	case fieldDriveFolder:
		if m.editing && m.idx == fieldDriveFolder {
			return m.editBuf + "▌"
		}
		return m.cfg.DrivePath
	case fieldRetention:
		return fmt.Sprintf("%d min", m.cfg.RetentionMinutes)
	case fieldDefaultClip:
		return fmt.Sprintf("%d s", m.cfg.DefaultClipSeconds)
	case fieldVoice:
		return toggle(!m.cfg.NoVoice)
	case fieldFeedback:
		return toggle(!m.cfg.NoFeedback)
	}
	return ""
}

func fieldLabel(i int) string {
	return []string{
		"Remoto Drive (←→ elegir)",
		"Carpeta en Drive (Enter para escribir)",
		"Retención de captura",
		"Clip por defecto",
		"Voz activada",
		"Avisos y sonido",
	}[i]
}

func (m *tuiModel) adjust(delta int) {
	switch m.idx {
	case fieldDriveRemote:
		options := append([]string{""}, m.remotes...)
		at := 0
		for i, name := range options {
			if name == m.cfg.DriveRemote {
				at = i
			}
		}
		m.cfg.DriveRemote = options[(at+delta+len(options))%len(options)]
	case fieldRetention:
		m.cfg.RetentionMinutes = clamp(m.cfg.RetentionMinutes+delta, 1, 120)
	case fieldDefaultClip:
		m.cfg.DefaultClipSeconds = clamp(m.cfg.DefaultClipSeconds+delta*5, 5, 300)
	case fieldVoice:
		m.cfg.NoVoice = !m.cfg.NoVoice
	case fieldFeedback:
		m.cfg.NoFeedback = !m.cfg.NoFeedback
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
	case tea.WindowSizeMsg:
		m.width = msg.Width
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
	case remotesMsg:
		m.remotes = msg.list
	case tea.KeyMsg:
		if m.editing {
			switch msg.String() {
			case "ctrl+c":
				m.stopChild()
				return m, tea.Quit
			case "enter":
				m.cfg.DrivePath = m.editBuf
				m.editing = false
				m.status = "carpeta Drive: " + m.cfg.DrivePath + " · s para aplicar"
			case "esc":
				m.editing = false
			case "backspace":
				r := []rune(m.editBuf)
				if len(r) > 0 {
					m.editBuf = string(r[:len(r)-1])
				}
			default:
				if msg.Type == tea.KeyRunes {
					m.editBuf += string(msg.Runes)
				}
			}
			return m, nil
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
		case "enter":
			if m.idx == fieldDriveFolder {
				m.editing = true
				m.editBuf = m.cfg.DrivePath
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
	tuiTitle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("205"))
	tuiDim     = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	tuiCursor  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("205"))
	tuiOK      = lipgloss.NewStyle().Foreground(lipgloss.Color("82"))
	tuiWarn    = lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
)

func (m *tuiModel) View() string {
	var b strings.Builder
	b.WriteString(tuiTitle.Render("ressy-clips") + tuiDim.Render("  —  configuración mínima\n\n"))
	drive := m.driveState()
	driveStyle := tuiWarn
	if m.cfg.DriveRemote != "" {
		driveStyle = tuiOK
	}
	daemonState := tuiWarn.Render("detenido")
	if m.running {
		daemonState = tuiOK.Render("corriendo")
	}
	fmt.Fprintf(&b, "Daemon: %s   Drive: %s   Modelo whisper: %s\n\n", daemonState, driveStyle.Render(drive), m.modelState())
	for i := 0; i < fieldCount; i++ {
		cursor := "  "
		label := fieldLabel(i)
		if i == m.idx {
			cursor = tuiCursor.Render("▸ ")
			label = tuiCursor.Render(label)
		}
		fmt.Fprintf(&b, "%s%s: %s\n", cursor, label, m.fieldValue(i))
	}
	b.WriteString("\n" + tuiDim.Render("Registro del daemon:") + "\n")
	m.mu.Lock()
	for _, line := range m.logs[max(0, len(m.logs)-5):] {
		b.WriteString(tuiDim.Render(line) + "\n")
	}
	m.mu.Unlock()
	fmt.Fprintf(&b, "\n%s\n", m.status)
	b.WriteString(tuiDim.Render("↑↓ navegar · ←→ ajustar/elegir remoto · Enter escribir carpeta · s guardar y aplicar · q salir") + "\n")
	return b.String()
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
