package capture

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestKmsgrabArgsZeroCopy1080p60(t *testing.T) {
	m := NewManager(Config{
		Backend: BackendKmsgrab, DRMDevice: "/dev/dri/card1", FFmpegBin: "ffmpeg",
		MonitorSource: "mon", MicSource: "mic", Framerate: 60, BitrateBps: 12_000_000, SegmentSeconds: 5,
	})
	joined := strings.Join(m.kmsgrabArgs("seg-%05d.mkv"), " ")
	for _, want := range []string{"-device /dev/dri/card1", "-f kmsgrab", "hwmap=derive_device=cuda", "scale_cuda=w=1920:h=1080:format=nv12", "h264_nvenc", "seg-%05d.mkv"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("args sin %q: %s", want, joined)
		}
	}
}

func TestUnknownBackendRejected(t *testing.T) {
	m := NewManager(Config{Backend: "nope", SegmentsDir: t.TempDir()})
	if err := m.Start(context.Background()); err == nil {
		t.Fatal("backend desconocido debe rechazarse al arrancar")
	}
}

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
	os.WriteFile(filepath.Join(dir, "capture.log"), nil, 0o644)
	removeEmptySegments(dir)
	if _, err := os.Stat(filepath.Join(dir, "seg-00001.mkv")); !os.IsNotExist(err) {
		t.Fatalf("segmento vacío debía borrarse, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "seg-00000.mkv")); err != nil {
		t.Fatalf("segmento con datos borrado por error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "capture.log")); err != nil {
		t.Fatalf("archivo ajeno borrado por error: %v", err)
	}
}
