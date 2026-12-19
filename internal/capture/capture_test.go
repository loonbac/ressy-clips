package capture

import (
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
