package capture

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

func TestAudioArgsPulseAmixAAC(t *testing.T) {
	m := NewManager(Config{SegmentSeconds: 2, MonitorSource: "mon", MicSource: "mic"})
	args := m.audioArgs("/tmp/seg-audio-%05d.mka")
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-f pulse -i mon", "-f pulse -i mic",
		"amix=inputs=2:weights=1 1:normalize=0", "-c:a aac", "-b:a 128k",
		"-f segment", "-segment_time 2", "-reset_timestamps 1", "seg-audio-%05d.mka",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("args de audio sin %q: %s", want, joined)
		}
	}
	if strings.Contains(joined, "-c:v") || strings.Contains(joined, "pipe:0") {
		t.Fatalf("args de audio no deben incluir video: %s", joined)
	}
}
