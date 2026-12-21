// Package capture graba la pantalla en continuo por segmentos codificados
// con NVENC y mantiene una retención acotada en disco. La extracción de un
// clip solo lee estos segmentos: ver internal/clips.
package capture

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrCaptureDied indica que un proceso hijo de captura terminó tras Start:
// la línea de tiempo deja de ser fiable y hay que decirlo, no seguir podando
// ni extrayendo clips de un buffer muerto.
var ErrCaptureDied = errors.New("proceso de captura terminado")

// Config reúne las rutas de binarios y los parámetros de captura.
type Config struct {
	RecorderBin   string // wf-recorder (wlr-screencopy) o ruta absoluta
	FFmpegBin     string
	FFProbeBin    string
	Output        string // salida de niri (p. ej. DP-2); vacío = la de wf-recorder por defecto
	MonitorSource string // fuente pulse del monitor (audio del sistema); respaldo si no hay pistas
	MicSource     string // fuente pulse del micrófono
	// AudioTracks son las pistas de audio separadas que se capturan por
	// segmentos. Cada una lleva su propia fuente Pulse y genera sus propios
	// archivos seg-audio-<name>-NNNNN.mka. Vacío = una sola pista mezclada
	// (monitor + micrófono), comportamiento anterior.
	AudioTracks    []AudioTrackConfig
	Framerate      int
	BitrateBps     int
	SegmentSeconds int
	Retention      time.Duration
	SegmentsDir    string
}

// AudioTrackConfig declara una pista de audio separada a capturar.
type AudioTrackConfig struct {
	Name   string // identificador sin guiones: escritorio, micro, discord
	Source string // fuente pulse (monitor de un bus o micrófono)
}

// AudioTrack es una pista de audio EMPAREJADA con un segmento de video:
// AudioPaths lista los segmentos de audio que SE SOLAPAN por reloj de pared con
// [Start, End]; Start es el inicio del primero (cero si no hay audio) y Covered
// dice si el audio cubre el segmento completo (con tolerancia
// audioCoverTolerance en cada borde).
type AudioTrack struct {
	Name    string
	Paths   []string
	Start   time.Time
	Covered bool
}

// Segment es un archivo de segmento cerrado con su inicio en la línea de tiempo.
// AudioExpected indica que la corrida levanta segmentadores de audio: un hueco
// de audio debe fallar la extracción, no degradarse en silencio a video solo.
// Tracks son las pistas de audio emparejadas por solape con [Start, End].
type Segment struct {
	Path          string
	Tracks        []AudioTrack
	AudioExpected bool
	Index         int
	Start         time.Time
	Duration      time.Duration
}

// End devuelve el instante en que termina el segmento.
func (s Segment) End() time.Time { return s.Start.Add(s.Duration) }

// segmentFile es un archivo de segmento antes de situarlo en la línea de tiempo.
// MTime es la hora de cierre del archivo (mtime). Cuando está disponible, el
// ancla de la línea de tiempo es (MTime - Duration) en vez del reloj de
// arranque del proceso, que precede al primer frame real.
type segmentFile struct {
	Path          string
	Tracks        []AudioTrack
	AudioExpected bool
	Index         int
	Duration      time.Duration
	MTime         time.Time
}

// audioSegInfo es un segmento de audio ya situado en la línea de tiempo.
type audioSegInfo struct {
	Path  string
	Start time.Time
	End   time.Time
}

// audioCoverTolerance es la tolerancia en cada borde para considerar que el
// audio cubre un segmento de video: los dos procesos no cierran al mismo
// instante y el primero/último paquete puede quedar unos ms dentro o fuera.
const audioCoverTolerance = 300 * time.Millisecond

// BuildTimeline sitúa archivos en orden por su duración acumulada desde el
// ancla del primer segmento. Si el primer archivo trae MTime (evidencia de
// cierre), el ancla es (MTime - Duration); así la línea de tiempo se ancla al
// contenido real y no al arranque del proceso grabador (que precede al primer
// frame). Si no hay MTime, se cae a start ajustado por history (segmentos ya
// podados) como respaldo.
func BuildTimeline(start time.Time, files []segmentFile, history map[int]time.Duration) []Segment {
	sorted := make([]segmentFile, len(files))
	copy(sorted, files)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Index < sorted[j].Index })
	out := make([]Segment, 0, len(sorted))
	if len(sorted) == 0 {
		return out
	}
	at := start
	for idx := 0; idx < sorted[0].Index; idx++ {
		at = at.Add(history[idx]) // 0 si no se conoce: no desplaza
	}
	// Ancla por evidencia de cierre del primer segmento disponible: evita el
	// sesgo de mgr.start (antes del primer frame real). Respaldo: start+history.
	if !sorted[0].MTime.IsZero() && sorted[0].Duration > 0 {
		at = sorted[0].MTime.Add(-sorted[0].Duration)
	}
	for _, f := range sorted {
		out = append(out, Segment{Path: f.Path, Tracks: f.Tracks, AudioExpected: f.AudioExpected, Index: f.Index, Start: at, Duration: f.Duration})
		at = at.Add(f.Duration)
	}
	return out
}

// Manager posee los procesos de captura y la línea de tiempo de segmentos.
type Manager struct {
	cfg     Config
	runDir  string
	start   time.Time
	wf      *exec.Cmd
	ffm     *exec.Cmd
	ffAudio *exec.Cmd
	stopped bool

	wfDone      chan struct{}
	ffDone      chan struct{}
	ffAudioDone chan struct{}
	failedErr   error

	// startProcesses arranca los procesos de una corrida en runDir. Es un hook
	// para pruebas: nil usa el arranque real (ffmpeg video+audio y grabador).
	startProcesses func(ctx context.Context, runDir string) error
	// restartLimit es el número máximo de reinicios seguidos de la captura antes
	// de rendirse con ErrCaptureDied. Cero usa maxRestartAttempts.
	restartLimit int
	// restartCount acumula reinicios desde el último arranque correcto; lo lleva
	// el supervisor.
	restartCount int

	// runMu serializa arranque/reinicio con Stop para que el supervisor no
	// levante procesos mientras se está cerrando la captura.
	runMu sync.Mutex

	// fatal es cerrado cuando el supervisor agota los reinicios y la captura
	// queda irrecuperable; el daemon lo observa para salir con error y dejar que
	// systemd lo reinicie (Restart=on-failure).
	fatal     chan struct{}
	fatalOnce sync.Once

	mu        sync.Mutex
	durations map[string]time.Duration
	byIndex   map[int]time.Duration

	// nowFn permite fijar el reloj en pruebas; nil usa time.Now.
	nowFn func() time.Time
}

func (m *Manager) now() time.Time {
	if m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

// NewManager crea un gestor; Start levanta los procesos.
func NewManager(cfg Config) *Manager {
	return &Manager{cfg: cfg, durations: map[string]time.Duration{}, byIndex: map[int]time.Duration{}, fatal: make(chan struct{})}
}

// isGSRBin dice si el binario configurado es gpu-screen-recorder.
func isGSRBin(bin string) bool {
	return filepath.Base(bin) == "gpu-screen-recorder"
}

// ResolveRecorderBin elige el grabador de pantalla efectivo. Con "auto" o vacío
// prefiere gpu-screen-recorder (captura zero-copy en VRAM → NVENC) cuando tanto
// el binario como el wrapper KMS privilegiado (/run/wrappers/bin/gsr-kms-server)
// están presentes; en caso contrario cae a wf-recorder.
func ResolveRecorderBin(configured string) string {
	return resolveRecorderBin(configured, canUseGSR)
}

func resolveRecorderBin(configured string, gsrAvailable func() bool) string {
	c := strings.TrimSpace(configured)
	if c != "" && c != "auto" {
		return c
	}
	if gsrAvailable != nil && gsrAvailable() {
		return "gpu-screen-recorder"
	}
	return "wf-recorder"
}

func canUseGSR() bool {
	if _, err := exec.LookPath("gpu-screen-recorder"); err != nil {
		return false
	}
	// En NixOS, programs.gpu-screen-recorder.enable = true instala el wrapper
	// con cap_sys_admin+ep en /run/wrappers/bin/gsr-kms-server. Sin él,
	// gpu-screen-recorder pediría autenticación interactiva en /dev/tty y
	// fallaría en un daemon systemd.
	info, err := os.Stat("/run/wrappers/bin/gsr-kms-server")
	return err == nil && !info.IsDir()
}

func (m *Manager) recorderArgs() []string {
	if isGSRBin(m.cfg.RecorderBin) {
		target := m.cfg.Output
		if target == "" {
			target = "screen"
		}
		fps := m.cfg.Framerate
		if fps <= 0 {
			fps = 60
		}
		kbps := m.cfg.BitrateBps / 1000
		if kbps <= 0 {
			kbps = 12000
		}
		// Sin -o: man gpu-screen-recorder.1 documenta "-o output: Required except
		// when outputting to stdout". Pasar "-o -" crea un archivo literal "./-"
		// en el directorio actual y deja stdout vacío.
		return []string{
			"-w", target,
			"-f", strconv.Itoa(fps),
			"-c", "mkv",
			"-k", "h264",
			"-fm", "cfr",
			"-bm", "cbr",
			"-q", strconv.Itoa(kbps),
			"-keyint", "0.5",
			"-encoder", "gpu",
		}
	}
	gop := m.cfg.Framerate / 2 // keyframe cada ~0,5 s: corte de clip preciso
	if gop < 1 {
		gop = 1
	}
	args := []string{"-r", strconv.Itoa(m.cfg.Framerate), "-c", "h264_nvenc",
		"-p", "preset=p1", "-p", fmt.Sprintf("gop=%d", gop),
		"-p", fmt.Sprintf("bitrate=%d", m.cfg.BitrateBps),
		"-m", "matroska", "-f", "pipe:1"}
	// Siempre continuo (--no-damage): el modo damage muestrea a tirones el
	// contenido de bajo fps (wallpaper a ~30 fps) al pasarlo a 60.
	args = append([]string{"--no-damage"}, args...)
	if m.cfg.Output != "" {
		args = append([]string{"-o", m.cfg.Output}, args...)
	}
	return args
}

const (
	// segmentListSize acota el tamaño de los CSV escritos por ffmpeg -f segment
	// para que no crezcan sin límite en corridas de días (500 entradas ≈ 20 KB,
	// más de 16 min a 2 s por segmento).
	segmentListSize = "500"
	// pruneInterval controla cada cuánto RunMaintainer poda segmentos viejos.
	pruneInterval = 10 * time.Second
)

func (m *Manager) videoArgs(pattern string) []string {
	listPath := filepath.Join(filepath.Dir(pattern), "seg-video.csv")
	return []string{"-hide_banner", "-loglevel", "warning",
		"-i", "pipe:0",
		"-map", "0:v", "-c:v", "copy",
		"-f", "segment", "-segment_time", strconv.Itoa(m.cfg.SegmentSeconds),
		"-segment_list", listPath, "-segment_list_type", "csv", "-segment_list_size", segmentListSize,
		"-reset_timestamps", "1", pattern}
}

// audioArgs construye el ffmpeg que segmenta el audio. Con AudioTracks vacío
// mantiene la pista única mezclada (monitor + micrófono) de antes; con pistas
// declaradas levanta una entrada Pulse y una salida segmentada por pista
// (seg-audio-<name>-NNNNN.mka).
func (m *Manager) audioArgs(runDir string) []string {
	// FLAC sin pérdida (no AAC): AAC agrega priming ~21 ms por segmento y
	// concat/trim lo acumula (deriva A/V). FLAC mantiene duraciones exactas por
	// cantidad de muestras y reduce ~2–3× el uso de RAM en tmpfs frente a PCM.
	base := []string{"-hide_banner", "-loglevel", "warning"}
	if len(m.cfg.AudioTracks) == 0 {
		return append(base,
			"-f", "pulse", "-i", m.cfg.MonitorSource,
			"-f", "pulse", "-i", m.cfg.MicSource,
			"-filter_complex", "[0:a][1:a]amix=inputs=2:weights=1 1:normalize=0[aout]",
			"-map", "[aout]",
			"-c:a", "flac",
			"-f", "segment", "-segment_time", strconv.Itoa(m.cfg.SegmentSeconds),
			"-segment_list", filepath.Join(runDir, "seg-audio.csv"),
			"-segment_list_type", "csv", "-segment_list_size", segmentListSize,
			"-reset_timestamps", "1", filepath.Join(runDir, "seg-audio-%05d.mka"))
	}
	args := append([]string{}, base...)
	for _, t := range m.cfg.AudioTracks {
		args = append(args, "-f", "pulse", "-i", t.Source)
	}
	for i, t := range m.cfg.AudioTracks {
		args = append(args,
			"-map", strconv.Itoa(i)+":a",
			"-c:a", "flac",
			"-f", "segment", "-segment_time", strconv.Itoa(m.cfg.SegmentSeconds),
			"-segment_list", filepath.Join(runDir, "seg-audio-"+t.Name+".csv"),
			"-segment_list_type", "csv", "-segment_list_size", segmentListSize,
			"-reset_timestamps", "1",
			filepath.Join(runDir, "seg-audio-"+t.Name+"-%05d.mka"))
	}
	return args
}

// Start crea el directorio de la corrida y levanta los procesos de captura.
// Si un proceso hijo muere después, el supervisor interno reinicia la captura
// en una corrida nueva (auto-recuperación) hasta restartLimit intentos.
func (m *Manager) Start(ctx context.Context) error {
	if err := os.MkdirAll(m.cfg.SegmentsDir, 0o755); err != nil {
		return fmt.Errorf("crear directorio de segmentos: %w", err)
	}
	m.mu.Lock()
	m.restartCount = 0
	m.mu.Unlock()
	if err := m.startOnce(ctx); err != nil {
		return err
	}
	go m.supervise(ctx)
	return nil
}

// maxRestartAttempts es el límite por defecto de reinicios seguidos antes de
// rendirse y dejar ErrCaptureDied a la vista.
const maxRestartAttempts = 5

// startOnce prepara un runDir nuevo y arranca los procesos de esa corrida.
func (m *Manager) startOnce(ctx context.Context) error {
	start := time.Now()
	runDir := filepath.Join(m.cfg.SegmentsDir, fmt.Sprintf("run-%d", start.UnixNano()))
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		return fmt.Errorf("crear directorio de corrida: %w", err)
	}
	m.mu.Lock()
	m.start = start
	m.runDir = runDir
	m.mu.Unlock()
	if m.startProcesses != nil {
		return m.startProcesses(ctx, runDir)
	}
	return m.startProcessesReal(ctx, runDir)
}

// startProcessesReal levanta dos ffmpeg (video y audio) y el grabador de
// pantalla alimentando al de video por una pipe. El segmentador de audio va en
// su propio proceso para que su grafo pulse/amix no bloquee la lectura de la
// pipe de video (eso duplicaba frames al grabar).
func (m *Manager) startProcessesReal(ctx context.Context, runDir string) error {
	videoPattern := filepath.Join(runDir, "seg-%05d.mkv")

	r, w, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("crear pipe captura: %w", err)
	}

	logPath := filepath.Join(runDir, "capture.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		r.Close()
		w.Close()
		return fmt.Errorf("crear log de captura: %w", err)
	}
	defer logFile.Close()

	m.ffm = exec.CommandContext(ctx, m.cfg.FFmpegBin, m.videoArgs(videoPattern)...)
	m.ffm.Stdin = r
	m.ffm.Stderr = logFile
	if err := m.ffm.Start(); err != nil {
		r.Close()
		w.Close()
		return fmt.Errorf("arrancar ffmpeg segmentador de video: %w", err)
	}
	r.Close()
	m.ffDone = make(chan struct{})
	go m.watch("ffmpeg segmentador de video", m.ffm, m.ffDone)

	m.ffAudio = exec.CommandContext(ctx, m.cfg.FFmpegBin, m.audioArgs(runDir)...)
	m.ffAudio.Stderr = logFile
	if err := m.ffAudio.Start(); err != nil {
		w.Close()
		m.ffm.Process.Kill()
		<-m.ffDone
		return fmt.Errorf("arrancar ffmpeg segmentador de audio: %w", err)
	}
	m.ffAudioDone = make(chan struct{})
	go m.watch("ffmpeg segmentador de audio", m.ffAudio, m.ffAudioDone)

	m.wf = exec.CommandContext(ctx, m.cfg.RecorderBin, m.recorderArgs()...)
	m.wf.Stdout = w
	m.wf.Stderr = logFile
	if err := m.wf.Start(); err != nil {
		w.Close()
		m.ffAudio.Process.Kill()
		<-m.ffAudioDone
		m.ffm.Process.Kill()
		<-m.ffDone
		return fmt.Errorf("arrancar grabador de pantalla (%s): %w", m.cfg.RecorderBin, err)
	}
	m.wfDone = make(chan struct{})
	go m.watch("grabador de pantalla", m.wf, m.wfDone)
	w.Close()
	log.Printf("captura iniciada en %s (salida %q, segmentos de %ds)", runDir, m.cfg.Output, m.cfg.SegmentSeconds)
	return nil
}

// supervise vigila la captura y la reinicia cuando muere un proceso hijo.
// Cada reinicio seguido consume un intento; tras restartLimit se rinde y deja
// ErrCaptureDied a la vista. Una captura que permanece viva stabilizationWindow
// reinicia el contador, para que un fallo aislado de hace horas no agote el cupo.
func (m *Manager) supervise(ctx context.Context) {
	m.mu.Lock()
	limit := m.restartLimit
	m.mu.Unlock()
	if limit <= 0 {
		limit = maxRestartAttempts
	}
	lastStart := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(supervisePoll):
		}
		m.mu.Lock()
		failed := m.failedErr
		stopped := m.stopped
		runDir := m.runDir
		if failed == nil && m.restartCount > 0 && time.Since(lastStart) >= stabilizeWindow {
			m.restartCount = 0
		}
		m.mu.Unlock()
		if !stopped && failed == nil && runDir != "" {
			if _, err := os.Stat(runDir); os.IsNotExist(err) {
				m.noteExit("directorio de corrida "+filepath.Base(runDir), err)
			}
		}
		if stopped {
			return
		}
		if failed == nil {
			continue
		}
		m.mu.Lock()
		fails := m.restartCount + 1
		m.restartCount = fails
		m.mu.Unlock()
		if fails > limit {
			m.mu.Lock()
			m.failedErr = fmt.Errorf("%w: %v (tras %d reinicios)", ErrCaptureDied, failed, limit)
			m.mu.Unlock()
			log.Printf("captura: límite de %d reinicios agotado, no se recupera", limit)
			m.fatalOnce.Do(func() { close(m.fatal) })
			return
		}
		// Backoff acotado: 1s, 2s, 4s… con techo de 8s.
		delay := time.Second << min(fails-1, 3)
		log.Printf("captura caída (%v); reintento %d/%d en %s", failed, fails, limit, delay)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		// Si mientras esperábamos alguien detuvo la captura, no arrancamos otra.
		m.mu.Lock()
		if m.stopped {
			m.mu.Unlock()
			return
		}
		m.failedErr = nil // un nuevo arranque parte limpio
		m.mu.Unlock()
		m.runMu.Lock()
		m.mu.Lock()
		stopped = m.stopped
		m.mu.Unlock()
		var err error
		if !stopped {
			lastStart = time.Now()
			err = m.startOnce(ctx)
		}
		m.runMu.Unlock()
		if err != nil {
			m.mu.Lock()
			if m.failedErr == nil {
				m.failedErr = fmt.Errorf("%w: %v", ErrCaptureDied, err)
			}
			m.mu.Unlock()
		}
	}
}

// Ventana de estabilización y sondeo del supervisor de captura.
const (
	supervisePoll   = 200 * time.Millisecond
	stabilizeWindow = 30 * time.Second
)

// watch espera a un proceso hijo y registra su muerte si no es un cierre ordenado.
func (m *Manager) watch(name string, cmd *exec.Cmd, done chan struct{}) {
	err := cmd.Wait()
	close(done)
	m.noteExit(name, err)
}

func (m *Manager) noteExit(name string, err error) {
	m.mu.Lock()
	if m.stopped || m.failedErr != nil {
		m.mu.Unlock()
		return
	}
	m.failedErr = fmt.Errorf("%w: %s (%v)", ErrCaptureDied, name, err)
	failed := m.failedErr
	m.mu.Unlock()
	log.Printf("captura caída: %v", failed)
}

// RunDir devuelve el directorio de la corrida en curso.
func (m *Manager) RunDir() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.runDir
}

// Fatal devuelve un canal que se cierra cuando la captura quedó irrecuperable
// tras agotar los reinicios. El daemon debe entonces salir con error para que
// systemd lo reinicie; si nadie lo observa, la captura sigue muerta.
func (m *Manager) Fatal() <-chan struct{} { return m.fatal }

// Stop interrumpe grabador y segmentadores y espera a que cierren los archivos.
// Toma runMu para esperar a que el supervisor no esté arrancando otra corrida.
func (m *Manager) Stop() {
	m.mu.Lock()
	m.stopped = true
	m.mu.Unlock()
	m.runMu.Lock()
	defer m.runMu.Unlock()
	m.stopProcesses()
}

// stopProcesses señala y espera a los procesos de la corrida actual. El
// llamante sostiene runMu si quiere impedir que el supervisor arranque otros.
func (m *Manager) stopProcesses() {
	if m.wf != nil && m.wf.Process != nil && m.wfDone != nil {
		m.wf.Process.Signal(os.Interrupt)
		select {
		case <-m.wfDone:
		case <-time.After(5 * time.Second):
			m.wf.Process.Kill()
			<-m.wfDone
		}
	}
	if m.ffAudio != nil && m.ffAudio.Process != nil && m.ffAudioDone != nil {
		if err := m.ffAudio.Process.Signal(os.Interrupt); err != nil {
			log.Printf("señal a ffmpeg segmentador de audio: %v", err)
		}
	}
	for _, proc := range []struct {
		cmd  *exec.Cmd
		done chan struct{}
	}{{m.ffm, m.ffDone}, {m.ffAudio, m.ffAudioDone}} {
		if proc.cmd == nil || proc.cmd.Process == nil || proc.done == nil {
			continue
		}
		select {
		case <-proc.done:
		case <-time.After(5 * time.Second):
			proc.cmd.Process.Kill()
			<-proc.done
		}
	}
	m.mu.Lock()
	runDir := m.runDir
	m.mu.Unlock()
	if runDir != "" {
		removeEmptySegments(runDir)
	}
}

// removeEmptySegments borra el segmento abierto que nunca recibió paquetes
// (0 bytes al cerrar), para no dejar basura de 0 bytes entre los segmentos.
func removeEmptySegments(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if _, _, _, ok := parseSegmentEntry(e.Name()); !ok {
			continue
		}
		info, err := e.Info()
		if err == nil && info.Size() == 0 {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// parseSegmentEntry reconoce los segmentos de video (seg-NNNNN.mkv) y de
// audio (seg-audio-NNNNN.mka legacy, o seg-audio-<track>-NNNNN.mka por pista) y
// devuelve (audio, pista, índice, ok). La pista es "" en el formato legacy.
func parseSegmentEntry(name string) (audio bool, track string, idx int, ok bool) {
	if strings.HasPrefix(name, "seg-audio-") && strings.HasSuffix(name, ".mka") {
		mid := strings.TrimSuffix(strings.TrimPrefix(name, "seg-audio-"), ".mka")
		if isDigits(mid) {
			n, err := strconv.Atoi(mid)
			if err != nil {
				return false, "", 0, false
			}
			return true, "", n, true
		}
		// seg-audio-<track>-NNNNN: la pista no lleva guiones.
		cut := strings.LastIndex(mid, "-")
		if cut <= 0 {
			return false, "", 0, false
		}
		track, num := mid[:cut], mid[cut+1:]
		if !isDigits(num) || !validTrackName(track) {
			return false, "", 0, false
		}
		n, err := strconv.Atoi(num)
		if err != nil {
			return false, "", 0, false
		}
		return true, track, n, true
	}
	n, ok := parseIndex(name)
	return false, "", n, ok
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// validTrackName acepta identificadores de pista simples (letras, dígitos,
// guion bajo) sin guiones para no confundir el sufijo de índice.
func validTrackName(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
			continue
		}
		return false
	}
	return true
}

func parseIndex(name string) (int, bool) {
	if !strings.HasPrefix(name, "seg-") || !strings.HasSuffix(name, ".mkv") {
		return 0, false
	}
	mid := strings.TrimSuffix(strings.TrimPrefix(name, "seg-"), ".mkv")
	n, err := strconv.Atoi(mid)
	return n, err == nil
}

// overlappingAudio devuelve los segmentos de audio cuyo intervalo [Start, End]
// se solapa (pos interior) con [start, end], en orden de la lista recibida.
// firstStart es el inicio del primero (cero si no hay solape) y covered indica
// que el primero empieza a lo sumo audioCoverTolerance después de start y el
// último acaba a lo sumo audioCoverTolerance antes de end.
func overlappingAudio(start, end time.Time, audioSegs []audioSegInfo) (paths []string, firstStart time.Time, covered bool) {
	var lastEnd time.Time
	for _, a := range audioSegs {
		if !a.End.After(start) || !a.Start.Before(end) {
			continue
		}
		if len(paths) == 0 {
			firstStart = a.Start
		}
		paths = append(paths, a.Path)
		if a.End.After(lastEnd) {
			lastEnd = a.End
		}
	}
	if len(paths) == 0 {
		return nil, time.Time{}, false
	}
	covered = !firstStart.After(start.Add(audioCoverTolerance)) &&
		!lastEnd.Before(end.Add(-audioCoverTolerance))
	return paths, firstStart, covered
}

// loadSegmentListDurations lee las duraciones escritas por `ffmpeg -f segment
// -segment_list_type csv` (líneas `archivo,inicio_s,fin_s`). Evita lanzar
// ffprobe para cada segmento cerrado; los archivos ausentes o malformados se
// ignoran y caen al respaldo de ffprobe.
func loadSegmentListDurations(runDir string) map[string]time.Duration {
	if runDir == "" {
		return nil
	}
	matches, err := filepath.Glob(filepath.Join(runDir, "seg-*.csv"))
	if err != nil || len(matches) == 0 {
		return nil
	}
	out := make(map[string]time.Duration)
	for _, csvPath := range matches {
		f, err := os.Open(csvPath)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			parts := strings.Split(line, ",")
			if len(parts) != 3 {
				continue
			}
			startSec, err1 := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
			endSec, err2 := strconv.ParseFloat(strings.TrimSpace(parts[2]), 64)
			if err1 != nil || err2 != nil ||
				math.IsNaN(startSec) || math.IsInf(startSec, 0) ||
				math.IsNaN(endSec) || math.IsInf(endSec, 0) ||
				endSec <= startSec || (endSec-startSec) > 86400 {
				continue
			}
			name := filepath.Base(strings.TrimSpace(parts[0]))
			if name == "" || name == "." {
				continue
			}
			out[filepath.Join(runDir, name)] = time.Duration((endSec - startSec) * float64(time.Second))
		}
		f.Close()
	}
	return out
}

func (m *Manager) probeDuration(ctx context.Context, path string) (time.Duration, error) {
	out, err := exec.CommandContext(ctx, m.cfg.FFProbeBin, "-v", "error",
		"-show_entries", "format=duration", "-of", "default=noprint_wrappers=1:nokey=1", path).Output()
	if err != nil {
		return 0, fmt.Errorf("ffprobe %s: %w", filepath.Base(path), err)
	}
	secs, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil {
		return 0, fmt.Errorf("duración no numérica en %s: %w", filepath.Base(path), err)
	}
	return time.Duration(secs * float64(time.Second)), nil
}

// Segments devuelve los segmentos cerrados ya situados en la línea de tiempo.
// El segmento que se está escribiendo se excluye: su duración aún no es estable.
//
// Emparejamiento por solape de reloj de pared: los segmentadores de video y
// audio no cortan al mismo ritmo (los timestamps del matroska que llegan por
// pipe hacen que segment_time=2 corte a ~4,17 s en video, mientras el audio por
// pulse corta a 2,0 s), así que emparejar por índice falla siempre. El audio se
// sitúa en su propia línea de tiempo: el primero empieza en (mtime − duración)
// y cada siguiente en el fin del anterior (mtime ≈ cierre ≈ inicio+duración).
// Cada video toma todos los segmentos de audio que se solapan con su intervalo.
func (m *Manager) Segments(ctx context.Context) ([]Segment, error) {
	m.mu.Lock()
	failed := m.failedErr
	runDir := m.runDir
	start := m.start
	m.mu.Unlock()
	if failed != nil {
		return nil, failed
	}
	entries, err := os.ReadDir(runDir)
	if err != nil {
		// El directorio de la corrida desapareció (barrido de /tmp, borrado
		// externo): la captura está muerta aunque los procesos sigan vivos.
		if os.IsNotExist(err) {
			m.noteExit("directorio de corrida "+filepath.Base(runDir), err)
		}
		return nil, fmt.Errorf("listar segmentos: %w", err)
	}
	var files []segmentFile
	var maxIdx = -1
	paths := map[int]string{}
	// audioByTrack: pista -> índice -> ruta. El formato legacy sin pista usa "".
	audioByTrack := map[string]map[int]string{}
	for _, e := range entries {
		if audio, track, idx, ok := parseSegmentEntry(e.Name()); audio {
			if audioByTrack[track] == nil {
				audioByTrack[track] = map[int]string{}
			}
			audioByTrack[track][idx] = filepath.Join(runDir, e.Name())
			continue
		} else if ok {
			paths[idx] = filepath.Join(runDir, e.Name())
			if idx > maxIdx {
				maxIdx = idx
			}
		}
	}
	m.mu.Lock()
	running := !m.stopped
	m.mu.Unlock()
	var csvDurs map[string]time.Duration
	csvLoaded := false
	lookupCSV := func(path string) (time.Duration, bool) {
		if !csvLoaded {
			csvDurs = loadSegmentListDurations(runDir)
			csvLoaded = true
		}
		d, ok := csvDurs[path]
		return d, ok
	}
	for idx, path := range paths {
		if running && idx == maxIdx {
			continue // aún abierto
		}
		m.mu.Lock()
		d, cached := m.durations[path]
		m.mu.Unlock()
		if !cached {
			if cd, ok := lookupCSV(path); ok {
				d = cd
			} else {
				d, err = m.probeDuration(ctx, path)
				if err != nil {
					continue // segmento a medio cerrar: se reintenta en la siguiente pasada
				}
			}
			m.mu.Lock()
			m.durations[path] = d
			m.byIndex[idx] = d
			m.mu.Unlock()
		}
		var mtime time.Time
		if info, statErr := os.Stat(path); statErr == nil {
			mtime = info.ModTime()
		}
		files = append(files, segmentFile{Path: path, AudioExpected: true, Index: idx, Duration: d, MTime: mtime})
	}
	m.mu.Lock()
	history := make(map[int]time.Duration, len(m.byIndex))
	for k, v := range m.byIndex {
		history[k] = v
	}
	m.mu.Unlock()
	// Línea de tiempo de audio por pista, por solape con la de video. El
	// segmento abierto (mayor índice) de cada pista se incluye si está cerrado
	// (no running) y su duración se probó antes.
	trackNames := make([]string, 0, len(audioByTrack))
	for name := range audioByTrack {
		trackNames = append(trackNames, name)
	}
	sort.Strings(trackNames)
	audioByTrackSegs := map[string][]audioSegInfo{}
	for _, name := range trackNames {
		audioByTrackSegs[name] = m.audioTimelineWithCSV(ctx, audioByTrack[name], running, lookupCSV)
	}
	segments := BuildTimeline(start, files, history)
	for i := range segments {
		for _, name := range trackNames {
			paths, first, covered := overlappingAudio(segments[i].Start, segments[i].End(), audioByTrackSegs[name])
			if len(paths) == 0 && !covered {
				// Pista sin audio en este segmento: se conserva de todos modos
				// para que el extractor sepa que se esperaba (p. ej. Discord).
				continue
			}
			segments[i].Tracks = append(segments[i].Tracks, AudioTrack{Name: name, Paths: paths, Start: first, Covered: covered})
		}
	}
	// Asegurar que cada pista configurada aparece en cada segmento, aunque sea
	// sin cobertura: el extractor decide con Covered=false y falla si la pista
	// era requerida.
	if len(m.cfg.AudioTracks) > 0 {
		for i := range segments {
			presence := map[string]bool{}
			for _, tr := range segments[i].Tracks {
				presence[tr.Name] = true
			}
			for _, cfg := range m.cfg.AudioTracks {
				if !presence[cfg.Name] {
					segments[i].Tracks = append(segments[i].Tracks, AudioTrack{Name: cfg.Name})
				}
			}
			sort.SliceStable(segments[i].Tracks, func(a, b int) bool { return segments[i].Tracks[a].Name < segments[i].Tracks[b].Name })
		}
	}
	return segments, nil
}

// audioTimeline sitúa los archivos de audio en la línea de tiempo a partir del
// mtime del primero (≈ cierre ≈ inicio+duración) y la duración acumulada.
// Devuelve los segmentos con duración conocida, en orden de índice. El último
// segmento, si la captura sigue corriendo, está aún abierto: se incluye con una
// duración estimada para que la cobertura alcance el presente (la extracción
// ocurre en "now").
//
// Regla de duración del último segmento abierto (running): se usa
// max(duración sondeada, now-start). La duración sondeada de un archivo en
// crecimiento puede quedarse atrás del tiempo real transcurrido; la cota
// relevante para la cobertura es el tiempo real (now-start). Si el sondeo
// falla, se usa solo la estimación (now-start). Para segmentos no últimos, un
// fallo de sondeo trunca la línea de tiempo (no se encadena sobre un hueco).
func (m *Manager) audioTimeline(ctx context.Context, audioPaths map[int]string, running bool) []audioSegInfo {
	return m.audioTimelineWithCSV(ctx, audioPaths, running, nil)
}

func (m *Manager) audioTimelineWithCSV(ctx context.Context, audioPaths map[int]string, running bool, lookupCSV func(string) (time.Duration, bool)) []audioSegInfo {
	idxs := make([]int, 0, len(audioPaths))
	maxIdx := -1
	for idx := range audioPaths {
		idxs = append(idxs, idx)
		if idx > maxIdx {
			maxIdx = idx
		}
	}
	sort.Ints(idxs)
	type audioFile struct {
		path     string
		mtime    time.Time
		duration time.Duration
		open     bool // último segmento aún abierto mientras corre la captura
	}
	var files []audioFile
	for _, idx := range idxs {
		isLastRunning := running && idx == maxIdx
		path := audioPaths[idx]
		m.mu.Lock()
		d, cached := m.durations[path]
		m.mu.Unlock()
		if !cached {
			if isLastRunning {
				// El último segmento está abierto: no lanzar ffprobe ni cachear
				// una duración parcial; se estima abajo con (now-start).
				info, statErr := os.Stat(path)
				if statErr != nil {
					break
				}
				files = append(files, audioFile{path: path, mtime: info.ModTime(), open: true})
				continue
			}
			if lookupCSV != nil {
				if cd, ok := lookupCSV(path); ok {
					d = cd
					cached = true
				}
			}
			if !cached {
				var err error
				d, err = m.probeDuration(ctx, path)
				if err != nil {
					break // hueco en la línea de audio: no encadenar lo que sigue
				}
			}
			m.mu.Lock()
			m.durations[path] = d
			m.mu.Unlock()
		}
		info, err := os.Stat(path)
		if err != nil {
			if isLastRunning {
				// Sin stat no se puede anclar; omitir.
				break
			}
			continue
		}
		files = append(files, audioFile{path: path, mtime: info.ModTime(), duration: d, open: isLastRunning})
	}
	if len(files) == 0 {
		return nil
	}
	// El primer audio empieza en (cierre − duración); los siguientes encadenan
	// por duración acumulada del anterior para no arrastrar el error de mtime
	// de cada segmento.
	start := files[0].mtime.Add(-files[0].duration)
	if files[0].open && files[0].duration <= 0 {
		// Primer y único segmento, abierto y sin duración sondeada: anclar en
		// mtime como aproximación; la duración estimada lo extenderá hasta now.
		start = files[0].mtime
	}
	out := make([]audioSegInfo, 0, len(files))
	for _, f := range files {
		dur := f.duration
		if f.open {
			estimated := m.now().Sub(start)
			if estimated < 0 {
				estimated = 0
			}
			if dur < estimated {
				dur = estimated
			}
		}
		end := start.Add(dur)
		out = append(out, audioSegInfo{Path: f.path, Start: start, End: end})
		start = end
	}
	return out
}

// Prune borra los segmentos anteriores a la retención configurada, junto con
// su audio emparejado (seg-audio-NNNNN.mka). Después barre los seg-audio-*.mka
// huérfanos por mtime contra el mismo corte de retención, aunque no tengan
// video emparejado (p. ej. si el video ya se podó o nunca existió).
func (m *Manager) Prune(ctx context.Context) error {
	segs, err := m.Segments(ctx)
	if err != nil {
		return err
	}
	cutoff := time.Now().Add(-m.cfg.Retention)
	keepAudio := map[string]bool{}
	for _, s := range segs {
		if s.End().After(cutoff) {
			for _, tr := range s.Tracks {
				for _, audioPath := range tr.Paths {
					keepAudio[audioPath] = true
				}
			}
		}
	}
	debug := debugEnabled()
	for _, s := range segs {
		if !s.End().After(cutoff) {
			if err := os.Remove(s.Path); err == nil {
				m.evictDuration(s.Path)
				// byIndex conserva la duración: sin ella, los segmentos
				// siguientes se situarían demasiado pronto en la línea de tiempo.
				if debug {
					log.Printf("segmento podado %s", filepath.Base(s.Path))
				}
				for _, tr := range s.Tracks {
					for _, audioPath := range tr.Paths {
						if keepAudio[audioPath] {
							continue
						}
						if err := os.Remove(audioPath); err == nil {
							m.evictDuration(audioPath)
							if debug {
								log.Printf("segmento de audio podado %s", filepath.Base(audioPath))
							}
						}
					}
				}
			}
		}
	}
	m.mu.Lock()
	pruneRunDir := m.runDir
	m.mu.Unlock()
	if entries, err := os.ReadDir(pruneRunDir); err == nil {
		for _, e := range entries {
			audio, _, _, ok := parseSegmentEntry(e.Name())
			if !ok || !audio {
				continue
			}
			info, err := e.Info()
			if err != nil || !info.ModTime().Before(cutoff) {
				continue
			}
			path := filepath.Join(pruneRunDir, e.Name())
			if keepAudio[path] {
				continue
			}
			if err := os.Remove(path); err == nil {
				m.evictDuration(path)
				if debug {
					log.Printf("segmento de audio podado %s", filepath.Base(path))
				}
			}
		}
	}
	return nil
}

func debugEnabled() bool {
	return strings.TrimSpace(os.Getenv("RESSY_DEBUG")) != ""
}

func (m *Manager) evictDuration(path string) {
	m.mu.Lock()
	delete(m.durations, path)
	m.mu.Unlock()
}

// RunMaintainer poda segmentos viejos hasta que el contexto se cancele.
func (m *Manager) RunMaintainer(ctx context.Context) {
	t := time.NewTicker(pruneInterval)
	defer t.Stop()
	var lastErr string
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := m.Prune(ctx); err != nil {
				// Un mismo error repetido cada 2 s inunda el journal mientras el
				// supervisor reintenta: se registra solo cuando cambia.
				if msg := err.Error(); msg != lastErr {
					log.Printf("poda de segmentos: %v", err)
					lastErr = msg
				}
			} else {
				lastErr = ""
			}
		}
	}
}

// DetectPulseSources lee `ffmpeg -sources pulse` y elige micrófono por defecto
// y un monitor real (alsa_output) para el audio del sistema. Los nombres
// devueltos se pueden sobrescribir por configuración.
func DetectPulseSources(ctx context.Context, ffmpegBin string) (mic, monitor string, err error) {
	cmd := exec.CommandContext(ctx, ffmpegBin, "-hide_banner", "-sources", "pulse")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", "", fmt.Errorf("listar fuentes pulse: %w", err)
	}
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	sc.Buffer(make([]byte, 64*1024), 64*1024)
	var monitors []string
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		isDefault := strings.HasPrefix(line, "*")
		name := fields[0]
		if isDefault {
			name = fields[1]
			mic = name
		}
		if strings.HasSuffix(name, ".monitor") {
			monitors = append(monitors, name)
		}
	}
	for _, mon := range monitors {
		if strings.HasPrefix(mon, "alsa_output.") {
			monitor = mon
			break
		}
	}
	if monitor == "" && len(monitors) > 0 {
		monitor = monitors[0]
	}
	if mic == "" || monitor == "" {
		return mic, monitor, fmt.Errorf("fuentes pulse incompletas (mic=%q monitor=%q)", mic, monitor)
	}
	return mic, monitor, nil
}
