package voice

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDefaultPromptMinimal(t *testing.T) {
	if DefaultPrompt != "Ressy, clipea, clip." {
		t.Fatalf("DefaultPrompt = %q, quiero el vocabulario mínimo", DefaultPrompt)
	}
}

func TestWhisperArgsIncludeVADWhenModelExists(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	vad := DefaultVADModelPath()
	if err := os.MkdirAll(filepath.Dir(vad), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(vad, []byte("vad"), 0o644); err != nil {
		t.Fatal(err)
	}
	tr := &WhisperTranscriber{Bin: "whisper-cli", Model: "m.bin", Lang: "es"}
	joined := strings.Join(tr.args("u.wav", "u", "", "m.bin"), " ")
	want := "--vad -vm " + vad + " -vt 0.50 -vspd 250 -vsd 100 -vp 30"
	if !strings.Contains(joined, want) {
		t.Fatalf("faltan flags VAD: %s", joined)
	}
}

func TestWhisperArgsOmitVADWhenModelMissing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tr := &WhisperTranscriber{Bin: "whisper-cli", Model: "m.bin", Lang: "es", VADModel: filepath.Join(t.TempDir(), "no-existe.bin")}
	args := tr.args("u.wav", "u", "", "m.bin")
	if slices.Contains(args, "--vad") {
		t.Fatalf("sin archivo VAD no deben pasarse flags: %v", args)
	}
}

func TestWhisperArgsUseConfiguredVADModel(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	vad := filepath.Join(t.TempDir(), "custom-vad.bin")
	if err := os.WriteFile(vad, []byte("vad"), 0o644); err != nil {
		t.Fatal(err)
	}
	tr := &WhisperTranscriber{Bin: "whisper-cli", Model: "m.bin", Lang: "es", VADModel: vad}
	joined := strings.Join(tr.args("u.wav", "u", "", "m.bin"), " ")
	if !strings.Contains(joined, "-vm "+vad) {
		t.Fatalf("debe usar el VAD configurado: %s", joined)
	}
}

func TestWhisperEnvCapsThreadsWithoutOverridingUser(t *testing.T) {
	got := whisperEnv([]string{"PATH=/usr/bin"})
	if !slices.Contains(got, "OPENBLAS_NUM_THREADS=2") {
		t.Fatalf("falta OPENBLAS_NUM_THREADS=2: %v", got)
	}
	if !slices.Contains(got, "OMP_NUM_THREADS=2") {
		t.Fatalf("falta OMP_NUM_THREADS=2: %v", got)
	}

	custom := whisperEnv([]string{"OPENBLAS_NUM_THREADS=4", "OMP_NUM_THREADS=1"})
	if !slices.Contains(custom, "OPENBLAS_NUM_THREADS=4") || slices.Contains(custom, "OPENBLAS_NUM_THREADS=2") {
		t.Fatalf("no debe pisar OPENBLAS_NUM_THREADS del usuario: %v", custom)
	}
	if !slices.Contains(custom, "OMP_NUM_THREADS=1") || slices.Contains(custom, "OMP_NUM_THREADS=2") {
		t.Fatalf("no debe pisar OMP_NUM_THREADS del usuario: %v", custom)
	}
}
