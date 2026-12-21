package voice

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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

func TestWhisperArgsExplicitMissingVADDoesNotFallbackToDefault(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	def := DefaultVADModelPath()
	if err := os.MkdirAll(filepath.Dir(def), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(def, []byte("vad"), 0o644); err != nil {
		t.Fatal(err)
	}
	tr := &WhisperTranscriber{Bin: "whisper-cli", Model: "m.bin", Lang: "es", VADModel: filepath.Join(t.TempDir(), "ausente.bin")}
	if args := tr.args("u.wav", "u", "", "m.bin"); slices.Contains(args, "--vad") {
		t.Fatalf("VADModel explícito ausente no debe caer al default: %v", args)
	}
}

func TestWhisperTranscribeFallsBackWithoutVADOnError(t *testing.T) {
	dir := t.TempDir()
	vad := filepath.Join(dir, "vad.bin")
	if err := os.WriteFile(vad, []byte("vad"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "fake-whisper")
	script := "#!/bin/sh\nfor a in \"$@\"; do [ \"$a\" = \"--vad\" ] && exit 1; done\nwhile [ $# -gt 0 ]; do\n  if [ \"$1\" = \"-of\" ]; then printf 'Ressy, clipea esto.\\n' > \"$2.txt\"; fi\n  shift\ndone\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	tr := &WhisperTranscriber{Bin: bin, Model: "m.bin", VADModel: vad, Lang: "es", Timeout: 5 * time.Second}
	got, err := tr.Transcribe(context.Background(), make([]int16, 160), 16000)
	if err != nil || got != "Ressy, clipea esto." {
		t.Fatalf("fallback sin VAD = (%q, %v), quiero ('Ressy, clipea esto.', nil)", got, err)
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
