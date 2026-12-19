package clips

import (
	"context"
	"errors"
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

// makeSegments genera 3 segmentos de 2 s (testsrc + tono) y su línea de tiempo.
func makeSegments(t *testing.T, dir string) []SegmentRef {
	t.Helper()
	cmd := exec.Command(ffmpegPath(t), "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=30:duration=6",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=6",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "30",
		"-c:a", "aac", "-f", "segment", "-segment_time", "2", "-reset_timestamps", "1",
		filepath.Join(dir, "seg-%05d.mkv"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generar segmentos: %v: %s", err, out)
	}
	audioCmd := exec.Command(ffmpegPath(t), "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=6",
		"-c:a", "aac", "-b:a", "128k", "-f", "segment", "-segment_time", "2", "-reset_timestamps", "1",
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
		audioPath := filepath.Join(dir, "seg-audio-0000"+strconv.Itoa(i)+".mka")
		if _, err := os.Stat(audioPath); err != nil {
			audioPath = ""
		}
		segs = append(segs, SegmentRef{Path: path, AudioPath: audioPath, Start: start, Duration: d})
		start = start.Add(d)
	}
	if len(segs) == 0 {
		t.Fatal("sin segmentos de prueba")
	}
	return segs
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
	segs[1].AudioPath = ""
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
