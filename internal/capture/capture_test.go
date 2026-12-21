package capture

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBuildTimelineAccountsForPrunedHistory(t *testing.T) {
	start := time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC)
	files := []segmentFile{{Path: "seg-00002.mkv", Index: 2, Duration: 5 * time.Second}}
	history := map[int]time.Duration{0: 5 * time.Second, 1: 7 * time.Second}
	got := BuildTimeline(start, files, history)
	if len(got) != 1 || !got[0].Start.Equal(start.Add(12*time.Second)) {
		t.Fatalf("inicio = %v, quiero %v", got, start.Add(12*time.Second))
	}
}

func TestRemoveEmptySegments(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "seg-00000.mkv"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(dir, "seg-00001.mkv"), nil, 0o644)
	os.WriteFile(filepath.Join(dir, "seg-audio-00001.mka"), nil, 0o644)
	os.WriteFile(filepath.Join(dir, "seg-audio-00000.mka"), []byte("a"), 0o644)
	os.WriteFile(filepath.Join(dir, "capture.log"), nil, 0o644)
	removeEmptySegments(dir)
	if _, err := os.Stat(filepath.Join(dir, "seg-00001.mkv")); !os.IsNotExist(err) {
		t.Fatalf("segmento vacío debía borrarse, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "seg-audio-00001.mka")); !os.IsNotExist(err) {
		t.Fatalf("segmento de audio vacío debía borrarse, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "seg-audio-00000.mka")); err != nil {
		t.Fatalf("segmento de audio con datos borrado por error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "seg-00000.mkv")); err != nil {
		t.Fatalf("segmento con datos borrado por error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "capture.log")); err != nil {
		t.Fatalf("archivo ajeno borrado por error: %v", err)
	}
}

func TestOverlappingAudio(t *testing.T) {
	base := time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC)
	mk := func(durs ...time.Duration) []audioSegInfo {
		var segs []audioSegInfo
		at := base
		for i, d := range durs {
			segs = append(segs, audioSegInfo{Path: fmt.Sprintf("a%d", i), Start: at, End: at.Add(d)})
			at = at.Add(d)
		}
		return segs
	}

	// Video span 4.2 s vs audio segments 2.0 s (3 overlap: [0,2],[2,4],[4,6]).
	paths, first, covered := overlappingAudio(base, base.Add(4200*time.Millisecond), mk(2*time.Second, 2*time.Second, 2*time.Second, 2*time.Second))
	if len(paths) != 3 || !covered || !first.Equal(base) {
		t.Fatalf("4.2s vs 2.0s: paths=%d first=%v covered=%v, quiero 3 paths covered=true", len(paths), first, covered)
	}

	// Audio starts 3 s late (only covers the last 1.2 s of a 4.2 s span).
	late := []audioSegInfo{{Path: "a0", Start: base.Add(3 * time.Second), End: base.Add(5 * time.Second)}}
	paths, _, covered = overlappingAudio(base, base.Add(4200*time.Millisecond), late)
	if len(paths) != 1 || covered {
		t.Fatalf("audio 3s tarde: paths=%v covered=%v, quiero 1 path covered=false", paths, covered)
	}

	// Audio ends early (covers first 1.2 s of a 4.2 s span).
	early := []audioSegInfo{{Path: "a0", Start: base.Add(-time.Second), End: base.Add(1200 * time.Millisecond)}}
	paths, _, covered = overlappingAudio(base, base.Add(4200*time.Millisecond), early)
	if len(paths) != 1 || covered {
		t.Fatalf("audio termina pronto: paths=%v covered=%v, quiero 1 path covered=false", paths, covered)
	}

	// No overlap at all.
	far := []audioSegInfo{{Path: "a0", Start: base.Add(10 * time.Second), End: base.Add(12 * time.Second)}}
	paths, first, covered = overlappingAudio(base, base.Add(4200*time.Millisecond), far)
	if len(paths) != 0 || !first.IsZero() || covered {
		t.Fatalf("sin solape: paths=%v first=%v covered=%v, quiero vacío/false", paths, first, covered)
	}
	paths, first, covered = overlappingAudio(base, base.Add(4200*time.Millisecond), nil)
	if len(paths) != 0 || !first.IsZero() || covered {
		t.Fatalf("sin audio: paths=%v first=%v covered=%v, quiero vacío/false", paths, first, covered)
	}
}

// Prune borra seg-audio-*.mka huérfanos por mtime aunque no tengan video
// emparejado, y conserva los recientes.
func TestPruneRemovesOrphanAudioOlderThanRetention(t *testing.T) {
	dir := t.TempDir()
	oldAudio := filepath.Join(dir, "seg-audio-00007.mka")
	newAudio := filepath.Join(dir, "seg-audio-00008.mka")
	os.WriteFile(oldAudio, []byte("a"), 0o644)
	os.WriteFile(newAudio, []byte("a"), 0o644)
	old := time.Now().Add(-10 * time.Minute)
	os.Chtimes(oldAudio, old, old)
	m := NewManager(Config{SegmentsDir: dir, Retention: 5 * time.Minute})
	m.runDir = dir
	if err := m.Prune(context.Background()); err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if _, err := os.Stat(oldAudio); !os.IsNotExist(err) {
		t.Fatalf("audio huérfano viejo debía podarse, stat err = %v", err)
	}
	if _, err := os.Stat(newAudio); err != nil {
		t.Fatalf("audio reciente borrado por error: %v", err)
	}
}

// Prune conserva el audio de borde que también solapa con un video retenido,
// incluso si su mtime es más viejo que el corte de retención; el audio
// referenciado solo por segmentos podados sí se borra.
func TestPruneKeepsAudioSharedWithRetainedSegment(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	start := now.Add(-10 * time.Minute)
	m := NewManager(Config{SegmentsDir: dir, Retention: 5 * time.Minute})
	m.runDir = dir
	m.start = start
	m.stopped = true
	videos := []string{
		filepath.Join(dir, "seg-00000.mkv"),
		filepath.Join(dir, "seg-00001.mkv"),
		filepath.Join(dir, "seg-00002.mkv"),
	}
	for i, v := range videos {
		os.WriteFile(v, []byte("v"), 0o644)
		m.durations[v] = 2 * time.Minute
		// Ancla por mtime (evidencia de cierre): inicio = mtime - duración.
		// Mantiene la línea de tiempo esperada [t-10m, t-8m, t-6m, t-4m].
		closeAt := start.Add(time.Duration(i+1) * 2 * time.Minute)
		os.Chtimes(v, closeAt, closeAt)
	}
	audio0 := filepath.Join(dir, "seg-audio-00000.mka")
	audio1 := filepath.Join(dir, "seg-audio-00001.mka")
	os.WriteFile(audio0, []byte("a"), 0o644)
	os.WriteFile(audio1, []byte("a"), 0o644)
	old0 := start.Add(3 * time.Minute) // inicio t-10m, fin t-7m
	old1 := now.Add(-10 * time.Minute)
	os.Chtimes(audio0, old0, old0)
	os.Chtimes(audio1, old1, old1)
	m.durations[audio0] = 3 * time.Minute // [t-10m, t-7m]
	m.durations[audio1] = 3 * time.Minute // [t-7m, t-4m]
	if err := m.Prune(context.Background()); err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if _, err := os.Stat(videos[0]); !os.IsNotExist(err) {
		t.Fatalf("video 0 debía podarse, stat err = %v", err)
	}
	if _, err := os.Stat(audio0); !os.IsNotExist(err) {
		t.Fatalf("audio solo del segmento podado debía borrarse, stat err = %v", err)
	}
	if _, err := os.Stat(audio1); err != nil {
		t.Fatalf("audio compartido con el segmento retenido borrado por error: %v", err)
	}
	if _, err := os.Stat(videos[2]); err != nil {
		t.Fatalf("video retenido borrado por error: %v", err)
	}
}

// audioTimeline corta la línea en un segmento de audio no sondeable para que
// la cobertura no pase por encima de un hueco.
func TestAudioTimelineTruncatesOnProbeFailure(t *testing.T) {
	dir := t.TempDir()
	a0 := filepath.Join(dir, "seg-audio-00000.mka")
	a2 := filepath.Join(dir, "seg-audio-00002.mka")
	os.WriteFile(a0, []byte("a"), 0o644)
	os.WriteFile(a2, []byte("a"), 0o644)
	m := NewManager(Config{SegmentsDir: dir, FFProbeBin: "ffprobe-inexistente-rc-capfix"})
	m.durations[a0] = 2 * time.Second
	m.durations[a2] = 2 * time.Second
	got := m.audioTimeline(context.Background(), map[int]string{
		0: a0,
		1: filepath.Join(dir, "seg-audio-00001.mka"),
		2: a2,
	}, false)
	if len(got) != 1 || got[0].Path != a0 {
		t.Fatalf("timeline = %v, quiero solo %s (truncada en el hueco)", got, a0)
	}
}

// El último segmento de audio, aún abierto mientras la captura corre, se
// incluye con duración estimada (now-start) para que la cobertura llegue al
// presente. La duración sondeada de un archivo en crecimiento puede quedarse
// corta; la cota relevante es el tiempo real.
func TestAudioTimelineIncludesOpenLastSegmentWhileRunning(t *testing.T) {
	dir := t.TempDir()
	a0 := filepath.Join(dir, "seg-audio-00000.mka")
	a1 := filepath.Join(dir, "seg-audio-00001.mka") // abierto (último, running)
	os.WriteFile(a0, []byte("a"), 0o644)
	os.WriteFile(a1, []byte("a"), 0o644)
	base := time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC)
	// a0 cerró a base+2s y duró 2s => [base, base+2s].
	os.Chtimes(a0, base.Add(2*time.Second), base.Add(2*time.Second))
	// a1 abierto: mtime de inicio aproximado; su duración real creció hasta now.
	os.Chtimes(a1, base.Add(2*time.Second), base.Add(2*time.Second))
	m := NewManager(Config{SegmentsDir: dir, FFProbeBin: "ffprobe-inexistente-rc-capfix"})
	m.durations[a0] = 2 * time.Second
	// a1 sondeado con duración corta (1s) — el archivo está creciendo.
	m.durations[a1] = 1 * time.Second
	// "now" es 4s después del inicio: el segmento abierto cubre hasta base+4s.
	m.nowFn = func() time.Time { return base.Add(4 * time.Second) }

	got := m.audioTimeline(context.Background(), map[int]string{0: a0, 1: a1}, true)
	if len(got) != 2 {
		t.Fatalf("timeline = %v, quiero 2 segmentos (incluido el abierto)", got)
	}
	if got[0].Path != a0 || !got[0].Start.Equal(base) || !got[0].End.Equal(base.Add(2*time.Second)) {
		t.Fatalf("seg0 = %+v, quiero [base, base+2s]", got[0])
	}
	// El abierto debe extenderse hasta now (max(1s sondeado, 2s estimado)=2s).
	if got[1].Path != a1 || !got[1].Start.Equal(base.Add(2*time.Second)) || !got[1].End.Equal(base.Add(4*time.Second)) {
		t.Fatalf("seg1 abierto = %+v, quiero [base+2s, base+4s]", got[1])
	}

	// Un ref de video cuya cola cae dentro del segmento abierto queda cubierto.
	paths, _, covered := overlappingAudio(base.Add(2*time.Second), base.Add(3900*time.Millisecond), got)
	if len(paths) != 1 || !covered {
		t.Fatalf("overlap cola en abierto: paths=%v covered=%v, quiero cubierto", paths, covered)
	}
}

// Con la captura detenida el último segmento se incluye con su duración
// sondeada (no se omite): todos los segmentos están cerrados.
func TestAudioTimelineIncludesLastSegmentWhenStopped(t *testing.T) {
	dir := t.TempDir()
	a0 := filepath.Join(dir, "seg-audio-00000.mka")
	a1 := filepath.Join(dir, "seg-audio-00001.mka")
	os.WriteFile(a0, []byte("a"), 0o644)
	os.WriteFile(a1, []byte("a"), 0o644)
	base := time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC)
	os.Chtimes(a0, base.Add(2*time.Second), base.Add(2*time.Second))
	os.Chtimes(a1, base.Add(4*time.Second), base.Add(4*time.Second))
	m := NewManager(Config{SegmentsDir: dir, FFProbeBin: "ffprobe-inexistente-rc-capfix"})
	m.durations[a0] = 2 * time.Second
	m.durations[a1] = 2 * time.Second
	got := m.audioTimeline(context.Background(), map[int]string{0: a0, 1: a1}, false)
	if len(got) != 2 {
		t.Fatalf("timeline = %v, quiero 2 segmentos (stopped incluye el último)", got)
	}
	if !got[1].End.Equal(base.Add(4 * time.Second)) {
		t.Fatalf("seg1 end = %v, quiero %v", got[1].End, base.Add(4*time.Second))
	}
}

func TestRecorderArgsAlwaysContinuous(t *testing.T) {
	m := NewManager(Config{Framerate: 60})
	found := false
	for _, a := range m.recorderArgs() {
		if a == "--no-damage" {
			found = true
		}
	}
	if !found {
		t.Fatalf("sin --no-damage: %v", m.recorderArgs())
	}
}

func TestVideoArgsNoPulse(t *testing.T) {
	m := NewManager(Config{SegmentSeconds: 2, MonitorSource: "mon", MicSource: "mic"})
	args := m.videoArgs("/tmp/seg-%05d.mkv")
	joined := strings.Join(args, " ")
	for _, banned := range []string{"pulse", "amix", "aac", "mon", "mic"} {
		if strings.Contains(joined, banned) {
			t.Fatalf("args de video contienen %q: %s", banned, joined)
		}
	}
	for _, want := range []string{"-i pipe:0", "-map 0:v", "-c:v copy", "-f segment", "-segment_time 2", "-reset_timestamps 1", "seg-%05d.mkv"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("args de video sin %q: %s", want, joined)
		}
	}
}

// Sin pistas configuradas se conserva la pista única mezclada (monitor+micro).
func TestAudioArgsPulseAmixPCM(t *testing.T) {
	m := NewManager(Config{SegmentSeconds: 2, MonitorSource: "mon", MicSource: "mic"})
	args := m.audioArgs("/tmp/run")
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-f pulse -i mon", "-f pulse -i mic",
		"amix=inputs=2:weights=1 1:normalize=0", "-c:a flac",
		"-f segment", "-segment_time 2", "-reset_timestamps 1", "/tmp/run/seg-audio-%05d.mka",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("args de audio sin %q: %s", want, joined)
		}
	}
	if strings.Contains(joined, "aac") {
		t.Fatalf("audio no debe usar aac (deriva por priming): %s", joined)
	}
	if strings.Contains(joined, "-c:v") || strings.Contains(joined, "pipe:0") {
		t.Fatalf("args de audio no deben incluir video: %s", joined)
	}
}

// Con pistas declaradas, un solo ffmpeg levanta una entrada pulse y una salida
// segmentada por pista (seg-audio-<name>-%05d.mka), sin amix.
func TestAudioArgsPerTrackSegments(t *testing.T) {
	m := NewManager(Config{
		SegmentSeconds: 2,
		AudioTracks: []AudioTrackConfig{
			{Name: "escritorio", Source: "ressy_escritorio.monitor"},
			{Name: "micro", Source: "mic"},
			{Name: "discord", Source: "ressy_discord.monitor"},
		},
	})
	args := m.audioArgs("/tmp/run")
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-f pulse -i ressy_escritorio.monitor",
		"-f pulse -i mic",
		"-f pulse -i ressy_discord.monitor",
		"-map 0:a", "-map 1:a", "-map 2:a",
		"/tmp/run/seg-audio-escritorio-%05d.mka",
		"/tmp/run/seg-audio-micro-%05d.mka",
		"/tmp/run/seg-audio-discord-%05d.mka",
		"-c:a flac", "-f segment", "-segment_time 2", "-reset_timestamps 1",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("args por pista sin %q: %s", want, joined)
		}
	}
	if strings.Contains(joined, "amix") {
		t.Fatalf("con pistas separadas no debe haber amix: %s", joined)
	}
	if strings.Contains(joined, "aac") {
		t.Fatalf("audio no debe usar aac: %s", joined)
	}
}

// parseSegmentEntry reconoce el formato legacy y el de pista.
func TestParseSegmentEntryTracks(t *testing.T) {
	cases := []struct {
		name      string
		wantAudio bool
		wantTrack string
		wantIdx   int
		wantOK    bool
	}{
		{"seg-00042.mkv", false, "", 42, true},
		{"seg-audio-00007.mka", true, "", 7, true},
		{"seg-audio-escritorio-00003.mka", true, "escritorio", 3, true},
		{"seg-audio-micro-00012.mka", true, "micro", 12, true},
		{"seg-audio-discord-00000.mka", true, "discord", 0, true},
		{"seg-audio-escritorio.mka", false, "", 0, false},
		{"seg-audio-escritorio-x.mka", false, "", 0, false},
		{"otro.txt", false, "", 0, false},
	}
	for _, c := range cases {
		audio, track, idx, ok := parseSegmentEntry(c.name)
		if audio != c.wantAudio || track != c.wantTrack || idx != c.wantIdx || ok != c.wantOK {
			t.Errorf("parseSegmentEntry(%q) = (%v,%q,%d,%v), quiero (%v,%q,%d,%v)",
				c.name, audio, track, idx, ok, c.wantAudio, c.wantTrack, c.wantIdx, c.wantOK)
		}
	}
}

// La captura debe auto-recuperarse cuando muere un proceso hijo (segmentador o
// grabador): el Manager reinicia los procesos con un runDir nuevo en vez de
// quedar muerto. Se verifica con el hook de arranque inyectable (arranca
// procesos falsos que mueren a voluntad).
func TestManagerRestartsWhenChildDies(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var starts atomic.Int32
	m := NewManager(Config{SegmentsDir: dir, Retention: 5 * time.Minute, SegmentSeconds: 2})
	m.startProcesses = func(ctx context.Context, runDir string) error {
		n := starts.Add(1)
		if n == 1 {
			// Primera corrida: el proceso hijo "muere" enseguida.
			m.noteExit("ffmpeg segmentador de audio", os.ErrClosed)
		}
		return nil
	}

	if err := m.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	// Esperar a que el supervisor reinicie una vez.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		n := int(starts.Load())
		failed := m.failedErr
		m.mu.Unlock()
		if n >= 2 && failed == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	m.mu.Lock()
	n := int(starts.Load())
	failed := m.failedErr
	m.mu.Unlock()
	m.Stop()
	if n < 2 {
		t.Fatalf("el supervisor no reinició la captura: starts=%d failed=%v", n, failed)
	}
}

// Un fallo de arranque repetido no debe provocar un bucle infinito: tras
// varios intentos el Manager termina con ErrCaptureDied explícito.
func TestManagerRestartGivesUpAfterLimit(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := NewManager(Config{SegmentsDir: dir, Retention: 5 * time.Minute})
	m.restartLimit = 3
	var calls atomic.Int32
	m.startProcesses = func(ctx context.Context, runDir string) error {
		n := calls.Add(1)
		if n == 1 {
			m.noteExit("ffmpeg segmentador de video", os.ErrClosed)
			return nil
		}
		return context.DeadlineExceeded
	}
	if err := m.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	deadline := time.Now().Add(30 * time.Second)
	var failed error
	for time.Now().Before(deadline) {
		m.mu.Lock()
		failed = m.failedErr
		n := int(calls.Load())
		m.mu.Unlock()
		if n > 1 && failed != nil && strings.Contains(failed.Error(), "reinicios") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	m.Stop()
	if failed == nil || !strings.Contains(failed.Error(), ErrCaptureDied.Error()) {
		t.Fatalf("tras %d fallos debe quedar ErrCaptureDied, got %v (llamadas=%d)", 3, failed, calls.Load())
	}
	if calls.Load() > 5 {
		t.Fatalf("el supervisor no debe reintentar sin límite: llamadas=%d", calls.Load())
	}
}

// El runDir nuevo no deja basura del intento fallido.
func TestManagerRestartCreatesFreshRunDir(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	var runs []string
	m := NewManager(Config{SegmentsDir: dir, Retention: 5 * time.Minute})
	m.startProcesses = func(ctx context.Context, runDir string) error {
		mu.Lock()
		runs = append(runs, runDir)
		n := len(runs)
		mu.Unlock()
		if n == 1 {
			m.noteExit("grabador de pantalla", os.ErrClosed)
		}
		return nil
	}
	if err := m.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(runs)
		mu.Unlock()
		if n >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	m.Stop()
	mu.Lock()
	defer mu.Unlock()
	if len(runs) < 2 || runs[0] == runs[1] {
		t.Fatalf("runDir debe cambiar entre intentos: %v", runs)
	}
	if fi, err := os.Stat(filepath.Dir(runs[0])); err != nil || !fi.IsDir() {
		t.Fatalf("dir de segmentos perdido: %v", err)
	}
}

func TestVideoAndAudioArgsIncludeSegmentListCSV(t *testing.T) {
	m := NewManager(Config{
		SegmentSeconds: 2,
		MonitorSource:  "mon",
		MicSource:      "mic",
		AudioTracks: []AudioTrackConfig{
			{Name: "escritorio", Source: "ressy_escritorio.monitor"},
			{Name: "micro", Source: "mic"},
		},
	})
	vJoined := strings.Join(m.videoArgs("/tmp/run/seg-%05d.mkv"), " ")
	for _, want := range []string{"-segment_list /tmp/run/seg-video.csv", "-segment_list_type csv", "-segment_list_size"} {
		if !strings.Contains(vJoined, want) {
			t.Fatalf("videoArgs sin %q: %s", want, vJoined)
		}
	}
	aJoined := strings.Join(m.audioArgs("/tmp/run"), " ")
	for _, want := range []string{
		"-segment_list /tmp/run/seg-audio-escritorio.csv",
		"-segment_list /tmp/run/seg-audio-micro.csv",
		"-segment_list_type csv",
		"-segment_list_size",
	} {
		if !strings.Contains(aJoined, want) {
			t.Fatalf("audioArgs sin %q: %s", want, aJoined)
		}
	}
	mLegacy := NewManager(Config{SegmentSeconds: 2, MonitorSource: "mon", MicSource: "mic"})
	lJoined := strings.Join(mLegacy.audioArgs("/tmp/run"), " ")
	if !strings.Contains(lJoined, "-segment_list /tmp/run/seg-audio.csv") {
		t.Fatalf("audioArgs legacy sin segment_list: %s", lJoined)
	}
}

func TestSegmentsReadsDurationsFromCSVWithoutFFProbe(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)
	v0 := filepath.Join(dir, "seg-00000.mkv")
	v1 := filepath.Join(dir, "seg-00001.mkv") // abierto (running=true)
	a0 := filepath.Join(dir, "seg-audio-micro-00000.mka")
	a1 := filepath.Join(dir, "seg-audio-micro-00001.mka")
	a2 := filepath.Join(dir, "seg-audio-micro-00002.mka") // abierto (running=true)
	for _, p := range []string{v0, v1, a0, a1, a2} {
		os.WriteFile(p, []byte("x"), 0o644)
	}
	os.Chtimes(v0, base.Add(4*time.Second), base.Add(4*time.Second))
	os.Chtimes(a0, base.Add(2*time.Second), base.Add(2*time.Second))
	os.Chtimes(a1, base.Add(4*time.Second), base.Add(4*time.Second))
	os.Chtimes(a2, base.Add(5*time.Second), base.Add(5*time.Second))

	os.WriteFile(filepath.Join(dir, "seg-video.csv"), []byte("seg-00000.mkv,0.000000,4.000000\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "seg-audio-micro.csv"), []byte(
		"seg-audio-micro-00000.mka,0.000000,2.000000\n"+
			"seg-audio-micro-00001.mka,2.000000,4.000000\n",
	), 0o644)

	m := NewManager(Config{
		SegmentsDir: dir,
		FFProbeBin:  "ffprobe-inexistente-no-debe-llamarse",
		AudioTracks: []AudioTrackConfig{{Name: "micro", Source: "mic"}},
	})
	m.runDir = dir
	m.start = base
	m.nowFn = func() time.Time { return base.Add(5 * time.Second) }

	segs, err := m.Segments(context.Background())
	if err != nil {
		t.Fatalf("Segments: %v", err)
	}
	if len(segs) != 1 {
		t.Fatalf("segs = %d, quiero 1 (v0 cerrado)", len(segs))
	}
	if segs[0].Duration != 4*time.Second {
		t.Fatalf("v0 duration = %v, quiero 4s", segs[0].Duration)
	}
	if len(segs[0].Tracks) != 1 || !segs[0].Tracks[0].Covered || len(segs[0].Tracks[0].Paths) != 2 {
		t.Fatalf("tracks = %+v, quiero micro cubierto con 2 segmentos", segs[0].Tracks)
	}
	// El segmento abierto a2 no debe haberse cacheado en m.durations.
	if _, cached := m.durations[a2]; cached {
		t.Fatalf("segmento de audio abierto %s no debe cachearse en durations", a2)
	}
}

func TestPruneEvictsRemovedSegmentsFromDurationsCache(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	start := now.Add(-10 * time.Minute)
	m := NewManager(Config{SegmentsDir: dir, Retention: 5 * time.Minute})
	m.runDir = dir
	m.start = start
	m.stopped = true

	v0 := filepath.Join(dir, "seg-00000.mkv")
	v1 := filepath.Join(dir, "seg-00001.mkv")
	a0 := filepath.Join(dir, "seg-audio-00000.mka")
	for _, p := range []string{v0, v1, a0} {
		os.WriteFile(p, []byte("x"), 0o644)
	}
	m.durations[v0] = 2 * time.Minute
	m.durations[v1] = 6 * time.Minute
	m.durations[a0] = 2 * time.Minute
	os.Chtimes(v0, start.Add(2*time.Minute), start.Add(2*time.Minute))
	os.Chtimes(v1, start.Add(8*time.Minute), start.Add(8*time.Minute))
	os.Chtimes(a0, start.Add(2*time.Minute), start.Add(2*time.Minute))

	if err := m.Prune(context.Background()); err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if _, ok := m.durations[v0]; ok {
		t.Fatalf("v0 podado debe salir de m.durations")
	}
	if _, ok := m.durations[a0]; ok {
		t.Fatalf("a0 podado debe salir de m.durations")
	}
	if _, ok := m.durations[v1]; !ok {
		t.Fatalf("v1 retenido debe seguir en m.durations")
	}
}

func TestRecorderArgsForGPUScreenRecorder(t *testing.T) {
	m := NewManager(Config{
		RecorderBin: "gpu-screen-recorder",
		Output:      "DP-2",
		Framerate:   60,
		BitrateBps:  12_000_000,
	})
	joined := strings.Join(m.recorderArgs(), " ")
	for _, want := range []string{
		"-w DP-2", "-f 60", "-c mkv", "-k h264",
		"-fm cfr", "-bm cbr", "-q 12000", "-keyint 0.5", "-encoder gpu",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("args GSR sin %q: %s", want, joined)
		}
	}
	if strings.Contains(joined, " -o ") {
		t.Fatalf("args GSR no debe llevar -o (debe emitir a stdout): %s", joined)
	}
	mDefaultOut := NewManager(Config{RecorderBin: "/usr/bin/gpu-screen-recorder", Framerate: 60, BitrateBps: 12_000_000})
	if !strings.Contains(strings.Join(mDefaultOut.recorderArgs(), " "), "-w screen") {
		t.Fatalf("sin Output debe usar -w screen: %v", mDefaultOut.recorderArgs())
	}
}

func TestResolveRecorderBin(t *testing.T) {
	if got := resolveRecorderBin("wf-recorder", func() bool { return true }); got != "wf-recorder" {
		t.Fatalf("explícito wf-recorder = %q, quiero wf-recorder", got)
	}
	if got := resolveRecorderBin("gpu-screen-recorder", func() bool { return false }); got != "gpu-screen-recorder" {
		t.Fatalf("explícito gpu-screen-recorder = %q, quiero gpu-screen-recorder", got)
	}
	if got := resolveRecorderBin("auto", func() bool { return true }); got != "gpu-screen-recorder" {
		t.Fatalf("auto con GSR disponible = %q, quiero gpu-screen-recorder", got)
	}
	if got := resolveRecorderBin("auto", func() bool { return false }); got != "wf-recorder" {
		t.Fatalf("auto sin GSR disponible = %q, quiero wf-recorder", got)
	}
	if got := resolveRecorderBin("", func() bool { return true }); got != "gpu-screen-recorder" {
		t.Fatalf("vacío con GSR disponible = %q, quiero gpu-screen-recorder", got)
	}
}

func TestLoadSegmentListDurationsIgnoresNonFiniteValues(t *testing.T) {
	dir := t.TempDir()
	csv := strings.Join([]string{
		"seg-00000.mkv,0.0,2.5",
		"seg-00001.mkv,NaN,2.0",
		"seg-00002.mkv,0.0,+Inf",
		"seg-00003.mkv,-Inf,1.0",
		"seg-00004.mkv,5.0,2.0",
	}, "\n") + "\n"
	os.WriteFile(filepath.Join(dir, "seg-video.csv"), []byte(csv), 0o644)
	got := loadSegmentListDurations(dir)
	if len(got) != 1 || got[filepath.Join(dir, "seg-00000.mkv")] != 2500*time.Millisecond {
		t.Fatalf("loadSegmentListDurations = %v, quiero solo seg-00000.mkv=2.5s", got)
	}
}

func TestPruneLogsOnlyWhenDebugEnabled(t *testing.T) {
	runCase := func(debugVal string) string {
		t.Setenv("RESSY_DEBUG", debugVal)
		dir := t.TempDir()
		runDir := filepath.Join(dir, "run-1")
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatal(err)
		}
		segPath := filepath.Join(runDir, "seg-00000.mkv")
		if err := os.WriteFile(segPath, []byte("vid"), 0o644); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-10 * time.Minute)
		_ = os.Chtimes(segPath, old, old)
		m := NewManager(Config{SegmentsDir: dir, SegmentSeconds: 2, Retention: 30 * time.Second})
		m.runDir = runDir
		m.start = old
		m.stopped = true
		m.durations[segPath] = 2 * time.Second
		var buf bytes.Buffer
		prevOut := log.Writer()
		log.SetOutput(&buf)
		defer log.SetOutput(prevOut)
		if err := m.Prune(context.Background()); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	if out := runCase(""); strings.Contains(out, "podado") {
		t.Fatalf("sin RESSY_DEBUG no debe loguear podas: %q", out)
	}
	if out := runCase("1"); !strings.Contains(out, "segmento podado seg-00000.mkv") {
		t.Fatalf("con RESSY_DEBUG=1 debe loguear poda: %q", out)
	}
}
