package clips

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func ffmpegPath(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg no disponible")
	}
	return p
}

func probeSeconds(t *testing.T, ffprobe, path string) float64 {
	t.Helper()
	out, err := exec.Command(ffprobe, "-v", "error", "-show_entries", "format=duration",
		"-of", "default=noprint_wrappers=1:nokey=1", path).Output()
	if err != nil {
		t.Fatalf("ffprobe %s: %v", path, err)
	}
	secs, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil {
		t.Fatalf("duración no numérica: %v", err)
	}
	return secs
}

// makeSegments genera 3 segmentos de video de 2 s y segmentos de audio de 1 s
// (testsrc + tono) y los sitúa en la misma línea de tiempo sintética por
// solape de reloj de pared, como en producción.
func makeSegments(t *testing.T, dir string) []SegmentRef {
	t.Helper()
	cmd := exec.Command(ffmpegPath(t), "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=30:duration=6",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "30",
		"-f", "segment", "-segment_time", "2", "-reset_timestamps", "1",
		filepath.Join(dir, "seg-%05d.mkv"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generar segmentos: %v: %s", err, out)
	}
	audioCmd := exec.Command(ffmpegPath(t), "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=6",
		"-c:a", "aac", "-b:a", "128k", "-f", "segment", "-segment_time", "1", "-reset_timestamps", "1",
		filepath.Join(dir, "seg-audio-%05d.mka"))
	if out, err := audioCmd.CombinedOutput(); err != nil {
		t.Fatalf("generar segmentos de audio: %v: %s", err, out)
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe no disponible")
	}
	entries, _ := os.ReadDir(dir)
	start := time.Now().Add(-time.Minute)
	var segs []SegmentRef
	for i := 0; i < 3; i++ {
		path := filepath.Join(dir, "seg-0000"+strconv.Itoa(i)+".mkv")
		found := false
		for _, e := range entries {
			if e.Name() == filepath.Base(path) {
				found = true
			}
		}
		if !found {
			continue
		}
		d := time.Duration(probeSeconds(t, ffprobe, path) * float64(time.Second))
		segs = append(segs, SegmentRef{Path: path, AudioExpected: true, Start: start, Duration: d})
		start = start.Add(d)
	}
	if len(segs) == 0 {
		t.Fatal("sin segmentos de prueba")
	}
	// Línea de tiempo de audio sintética: como en producción, el audio arranca
	// unos ms después que el video (medido ~66 ms) y encadena duraciones reales
	// de los .mka. Así se ejercita también el itsoffset positivo.
	var audioSegs []audioSpan
	audioStart := segs[0].Start.Add(40 * time.Millisecond)
	for i := 0; i < 20; i++ {
		ap := filepath.Join(dir, fmt.Sprintf("seg-audio-%05d.mka", i))
		if _, err := os.Stat(ap); err != nil {
			continue
		}
		ad := time.Duration(probeSeconds(t, ffprobe, ap) * float64(time.Second))
		audioSegs = append(audioSegs, audioSpan{path: ap, start: audioStart, end: audioStart.Add(ad)})
		audioStart = audioStart.Add(ad)
	}
	for i := range segs {
		segs[i].AudioPaths, segs[i].AudioStart, segs[i].AudioCovered = overlapAudio(segs[i].Start, segs[i].End(), audioSegs)
	}
	return segs
}

// audioSpan y overlapAudio replican localmente la regla de solape de
// internal/capture (el test no puede importar capture desde clips para no
// acoplar el extractor).
type audioSpan struct {
	path       string
	start, end time.Time
}

const testAudioCoverTolerance = 300 * time.Millisecond

func overlapAudio(start, end time.Time, audioSegs []audioSpan) (paths []string, firstStart time.Time, covered bool) {
	var lastEnd time.Time
	for _, a := range audioSegs {
		if !a.end.After(start) || !a.start.Before(end) {
			continue
		}
		if len(paths) == 0 {
			firstStart = a.start
		}
		paths = append(paths, a.path)
		if a.end.After(lastEnd) {
			lastEnd = a.end
		}
	}
	if len(paths) == 0 {
		return nil, time.Time{}, false
	}
	covered = !firstStart.After(start.Add(testAudioCoverTolerance)) &&
		!lastEnd.Before(end.Add(-testAudioCoverTolerance))
	return paths, firstStart, covered
}

func TestExtractByRemux(t *testing.T) {
	ff := ffmpegPath(t)
	tmp := t.TempDir()
	segs := makeSegments(t, tmp)
	end := segs[len(segs)-1].End()
	out := filepath.Join(tmp, "out", "clip.mp4")
	err := Extract(context.Background(), ff, segs, end, 3*time.Second, out)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	ffprobe, _ := exec.LookPath("ffprobe")
	got := probeSeconds(t, ffprobe, out)
	if got < 2 || got > 4.5 {
		t.Fatalf("duración del clip = %.2fs, quiero ~3s redondeado a segmentos (<=4,5s)", got)
	}
}

func TestExtractBeyondLastSegmentLeavesNoFile(t *testing.T) {
	ff := ffmpegPath(t)
	tmp := t.TempDir()
	segs := makeSegments(t, tmp)
	out := filepath.Join(tmp, "clip.mp4")
	end := segs[len(segs)-1].End().Add(2 * time.Second)
	err := Extract(context.Background(), ff, segs, end, 3*time.Second, out)
	if !errors.Is(err, ErrWindowNotCovered) {
		t.Fatalf("err = %v, quiero ErrWindowNotCovered", err)
	}
	if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
		t.Fatalf("no debía quedar archivo; stat err = %v", statErr)
	}
}

func TestExtractBeforeRetentionLeavesNoFile(t *testing.T) {
	ff := ffmpegPath(t)
	tmp := t.TempDir()
	segs := makeSegments(t, tmp)
	out := filepath.Join(tmp, "clip.mp4")
	err := Extract(context.Background(), ff, segs, segs[0].Start, 30*time.Second, out)
	if !errors.Is(err, ErrBeforeRetention) {
		t.Fatalf("err = %v, quiero ErrBeforeRetention", err)
	}
	if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
		t.Fatalf("no debía quedar archivo; stat err = %v", statErr)
	}
}

// Regresión: con -ss de salida + copy, el video conservaba el pts del primer
// keyframe (p. ej. 3,514 s) mientras el audio se rebaseaba a 0: el clip se
// abría congelado y con audio/video desincronizados. Las pistas deben
// empezar alineadas.
func TestExtractAudioGapLeavesNoFile(t *testing.T) {
	ff := ffmpegPath(t)
	tmp := t.TempDir()
	segs := makeSegments(t, tmp)
	if len(segs) < 3 {
		t.Fatalf("quiero 3 segmentos, hay %d", len(segs))
	}
	segs[1].AudioCovered = false
	out := filepath.Join(tmp, "clip.mp4")
	end := segs[len(segs)-1].End()
	err := Extract(context.Background(), ff, segs, end, 3*time.Second, out)
	if !errors.Is(err, ErrWindowNotCovered) {
		t.Fatalf("err = %v, quiero ErrWindowNotCovered", err)
	}
	if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
		t.Fatalf("no debía quedar archivo; stat err = %v", statErr)
	}
}

// Regresión R4-003: si la captura espera audio y ningún segmento elegido lo
// trae (p. ej. Pulse atascado antes de entregar datos), no se degrada en
// silencio a video solo.
func TestExtractExpectedAudioMissingLeavesNoFile(t *testing.T) {
	ff := ffmpegPath(t)
	tmp := t.TempDir()
	segs := makeSegments(t, tmp)
	for i := range segs {
		segs[i].AudioPaths = nil
		segs[i].AudioStart = time.Time{}
		segs[i].AudioCovered = false
		segs[i].AudioExpected = true
	}
	out := filepath.Join(tmp, "clip.mp4")
	end := segs[len(segs)-1].End()
	err := Extract(context.Background(), ff, segs, end, 3*time.Second, out)
	if !errors.Is(err, ErrWindowNotCovered) {
		t.Fatalf("err = %v, quiero ErrWindowNotCovered", err)
	}
	if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
		t.Fatalf("no debía quedar archivo; stat err = %v", statErr)
	}
}

// Legacy/sintético sin AudioExpected ni audio conserva el respaldo de video solo.
func TestExtractLegacyNoAudioSucceeds(t *testing.T) {
	ff := ffmpegPath(t)
	tmp := t.TempDir()
	segs := makeSegments(t, tmp)
	for i := range segs {
		segs[i].AudioPaths = nil
		segs[i].AudioStart = time.Time{}
		segs[i].AudioCovered = false
		segs[i].AudioExpected = false
	}
	out := filepath.Join(tmp, "clip.mp4")
	end := segs[len(segs)-1].End()
	if err := Extract(context.Background(), ff, segs, end, 3*time.Second, out); err != nil {
		t.Fatalf("Extract legacy sin audio: %v", err)
	}
	if _, statErr := os.Stat(out); statErr != nil {
		t.Fatalf("debía crear el clip legacy: %v", statErr)
	}
}

// Legacy con audio embebido en el mismo mkv (sin AudioPaths ni
// AudioExpected): el remux debe conservar la pista de audio del archivo.
func TestExtractLegacyEmbeddedAudioPreserved(t *testing.T) {
	ff := ffmpegPath(t)
	tmp := t.TempDir()
	cmd := exec.Command(ff, "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=30:duration=4",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=4",
		"-map", "0:v", "-map", "1:a",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "30",
		"-c:a", "aac", "-b:a", "128k", "-shortest",
		"-f", "segment", "-segment_time", "2", "-reset_timestamps", "1",
		filepath.Join(tmp, "seg-%05d.mkv"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generar segmentos con audio embebido: %v: %s", err, out)
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe no disponible")
	}
	start := time.Now().Add(-time.Minute)
	var segs []SegmentRef
	for i := 0; i < 10; i++ {
		path := filepath.Join(tmp, fmt.Sprintf("seg-%05d.mkv", i))
		if _, statErr := os.Stat(path); statErr != nil {
			continue
		}
		d := time.Duration(probeSeconds(t, ffprobe, path) * float64(time.Second))
		segs = append(segs, SegmentRef{Path: path, Start: start, Duration: d})
		start = start.Add(d)
	}
	if len(segs) == 0 {
		t.Fatal("sin segmentos de prueba")
	}
	out := filepath.Join(tmp, "clip.mp4")
	if err := Extract(context.Background(), ff, segs, segs[len(segs)-1].End(), 2*time.Second, out); err != nil {
		t.Fatalf("Extract legacy con audio embebido: %v", err)
	}
	streams, err := exec.Command(ffprobe, "-v", "error", "-show_entries", "stream=codec_type",
		"-of", "csv=p=0", out).Output()
	if err != nil {
		t.Fatalf("ffprobe streams: %v", err)
	}
	got := string(streams)
	if !strings.Contains(got, "audio") || !strings.Contains(got, "video") {
		t.Fatalf("el clip legacy debía conservar audio y video, streams = %q", got)
	}
}

func TestExtractAlignsStreamStarts(t *testing.T) {
	ff := ffmpegPath(t)
	tmp := t.TempDir()
	segs := makeSegments(t, tmp)
	end := segs[len(segs)-1].End()
	out := filepath.Join(tmp, "aligned.mp4")
	if err := Extract(context.Background(), ff, segs, end, 3*time.Second, out); err != nil {
		t.Fatalf("Extract: %v", err)
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe no disponible")
	}
	outBytes, err := exec.Command(ffprobe, "-v", "error",
		"-show_entries", "stream=codec_type,start_time",
		"-of", "csv=p=0", out).Output()
	if err != nil {
		t.Fatalf("ffprobe: %v", err)
	}
	starts := map[string]float64{}
	for _, line := range strings.Split(strings.TrimSpace(string(outBytes)), "\n") {
		f := strings.Split(line, ",")
		if len(f) != 2 {
			continue
		}
		v, perr := strconv.ParseFloat(f[1], 64)
		if perr != nil {
			t.Fatalf("start_time no numérico: %q", line)
		}
		starts[f[0]] = v
	}
	diff := starts["video"] - starts["audio"]
	if diff < 0 {
		diff = -diff
	}
	if diff > 0.1 {
		t.Fatalf("pistas desalineadas: video=%.3f audio=%.3f", starts["video"], starts["audio"])
	}
}
