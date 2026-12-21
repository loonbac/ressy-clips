package voice

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWhisperServerInferSendsWAVAndPrompt(t *testing.T) {
	var gotPrompt string
	var gotFormat string
	var gotFileLen int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/inference" {
			http.NotFound(w, r)
			return
		}
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		gotPrompt = r.FormValue("prompt")
		gotFormat = r.FormValue("response_format")
		f, _, err := r.FormFile("file")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		defer f.Close()
		b, _ := io.ReadAll(f)
		gotFileLen = len(b)
		_, _ = w.Write([]byte("  Ressy, clipea esto. \n"))
	}))
	defer ts.Close()

	srv := newWhisperServer()
	wav := writeWAV(make([]int16, 160), 16000)
	got, err := srv.infer(context.Background(), ts.URL, wav, "Ressy, clipea, clip.")
	if err != nil {
		t.Fatalf("infer err = %v", err)
	}
	if got != "Ressy, clipea esto." {
		t.Fatalf("got = %q, quiero %q", got, "Ressy, clipea esto.")
	}
	if gotPrompt != "Ressy, clipea, clip." || gotFormat != "text" || gotFileLen != len(wav) {
		t.Fatalf("multipart recibido: prompt=%q format=%q fileLen=%d (want %d)", gotPrompt, gotFormat, gotFileLen, len(wav))
	}
}

func TestWhisperServerArgsAndFallbackToCLI(t *testing.T) {
	args := serverArgs(8123, "/m/small.bin", "es", "/m/vad.bin")
	joined := strings.Join(args, " ")
	for _, want := range []string{"--host 127.0.0.1", "--port 8123", "-m /m/small.bin", "-l es", "-t 2", "--vad -vm /m/vad.bin"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("serverArgs sin %q: %s", want, joined)
		}
	}

	// Si whisper-server falla al arrancar, WhisperTranscriber cae limpiamente a whisper-cli.
	dir := t.TempDir()
	badSrv := filepath.Join(dir, "whisper-server")
	if err := os.WriteFile(badSrv, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(dir, "whisper-cli")
	script := "#!/bin/sh\nwhile [ $# -gt 0 ]; do\n  if [ \"$1\" = \"-of\" ]; then printf 'Ressy, clipea 15 segundos.\\n' > \"$2.txt\"; fi\n  shift\ndone\n"
	if err := os.WriteFile(cli, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	tr := &WhisperTranscriber{Bin: cli, ServerBin: badSrv, Model: "m.bin", Lang: "es", Timeout: 5 * time.Second}
	defer tr.Close()
	got, err := tr.Transcribe(context.Background(), make([]int16, 160), 16000)
	if err != nil || got != "Ressy, clipea 15 segundos." {
		t.Fatalf("fallback a CLI = (%q, %v), quiero ('Ressy, clipea 15 segundos.', nil)", got, err)
	}
}

func TestWhisperServerCloseStopsProcess(t *testing.T) {
	srv := newWhisperServer()
	srv.close()
	if _, err := srv.ensureRunning(context.Background(), "whisper-server", "m.bin", "es", "", time.Minute); err == nil {
		t.Fatal("ensureRunning tras close debe fallar")
	}
}
