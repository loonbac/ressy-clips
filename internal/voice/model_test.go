package voice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureModelDownloadsAndVerifies(t *testing.T) {
	payload := []byte("fake-model-bytes")
	sum := sha256.Sum256(payload)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(payload)
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "m directed", "model.bin")
	if err := ensureModelFrom(context.Background(), path, srv.URL, hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(payload) {
		t.Fatalf("modelo descargado mal: %v %q", err, got)
	}
}

func TestEnsureModelRejectsBadChecksum(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("otro"))
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "model.bin")
	if err := ensureModelFrom(context.Background(), path, srv.URL, "0000"); err == nil {
		t.Fatal("checksum incorrecto debe rechazarse")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("no debe quedar modelo con checksum malo")
	}
}

func TestDefaultVADModelPathAndEnsure(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	want := filepath.Join(home, ".local", "share", "ressy-clips", "models", "ggml-silero-v5.1.2.bin")
	if got := DefaultVADModelPath(); got != want {
		t.Fatalf("DefaultVADModelPath() = %q, quiero %q", got, want)
	}
	if !strings.HasSuffix(VADModelURL, "/ggml-silero-v5.1.2.bin") {
		t.Fatalf("URL VAD inesperada: %q", VADModelURL)
	}
	if VADModelSHA256 != "29940d98d42b91fbd05ce489f3ecf7c72f0a42f027e4875919a28fb4c04ea2cf" {
		t.Fatalf("SHA256 VAD inesperado: %q", VADModelSHA256)
	}
	if err := os.MkdirAll(filepath.Dir(want), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(want, []byte("vad"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := EnsureVADModel(context.Background()); err != nil {
		t.Fatalf("EnsureVADModel con archivo presente: %v", err)
	}
}

func TestDefaultModelIsSmallQ5(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if !strings.HasSuffix(DefaultModelURL, "/ggml-small-q5_1.bin") {
		t.Fatalf("URL del modelo por defecto debe ser small q5_1: %q", DefaultModelURL)
	}
	if DefaultModelSHA256 != "ae85e4a935d7a567bd102fe55afc16bb595bdb618e11b2fc7591bc08120411bb" {
		t.Fatalf("SHA256 del modelo por defecto inesperado: %q", DefaultModelSHA256)
	}
	want := filepath.Join(home, ".local", "share", "ressy-clips", "models", "ggml-small-q5_1.bin")
	if got := DefaultModelPath(); got != want {
		t.Fatalf("DefaultModelPath() = %q, quiero %q", got, want)
	}
	if got := DefaultSmallModelPath(); got != want {
		t.Fatalf("DefaultSmallModelPath() = %q, quiero %q", got, want)
	}
	if SmallModelURL != DefaultModelURL || SmallModelSHA256 != DefaultModelSHA256 {
		t.Fatalf("SmallModel debe seguir compatible: url=%q sha=%q", SmallModelURL, SmallModelSHA256)
	}
}
