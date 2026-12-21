package voice

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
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

func TestWhisperServerTimeoutFallsBackToCLI(t *testing.T) {
	dir := t.TempDir()
	hangSrv := filepath.Join(dir, "whisper-server")
	if err := os.WriteFile(hangSrv, []byte("#!/bin/sh\nsleep 5\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(dir, "whisper-cli")
	script := "#!/bin/sh\nwhile [ $# -gt 0 ]; do\n  if [ \"$1\" = \"-of\" ]; then printf 'Ressy, clipea esto.\\n' > \"$2.txt\"; fi\n  shift\ndone\n"
	if err := os.WriteFile(cli, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	tr := &WhisperTranscriber{Bin: cli, ServerBin: hangSrv, Model: "m.bin", Lang: "es", Timeout: 250 * time.Millisecond}
	defer tr.Close()
	got, err := tr.Transcribe(context.Background(), make([]int16, 160), 16000)
	if err != nil || got != "Ressy, clipea esto." {
		t.Fatalf("fallback tras timeout del servidor = (%q, %v), quiero ('Ressy, clipea esto.', nil)", got, err)
	}
}

// TestWhisperServerHelperProcess actúa como stub HTTP de whisper-server en un
// subproceso real cuando RESSY_TEST_WHISPER_SERVER=1.
func TestWhisperServerHelperProcess(t *testing.T) {
	if os.Getenv("RESSY_TEST_WHISPER_SERVER") != "1" {
		return
	}
	port := ""
	for i := 0; i < len(os.Args)-1; i++ {
		if os.Args[i] == "--port" {
			port = os.Args[i+1]
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/inference", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "pid=%d\n", os.Getpid())
	})
	_ = http.ListenAndServe("127.0.0.1:"+port, mux)
	os.Exit(0)
}

func TestWhisperServerReusesProcessAndStopsOnIdleAndClose(t *testing.T) {
	dir := t.TempDir()
	wrapper := filepath.Join(dir, "whisper-server")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("#!/bin/sh\nexec env RESSY_TEST_WHISPER_SERVER=1 %q -test.run=^TestWhisperServerHelperProcess$ -- \"$@\"\n", exe)
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	tr := &WhisperTranscriber{Bin: "whisper-cli", ServerBin: wrapper, Model: "m.bin", Lang: "es", IdleTimeout: 250 * time.Millisecond, Timeout: 5 * time.Second}
	defer tr.Close()

	p1, err := tr.Transcribe(context.Background(), make([]int16, 160), 16000)
	if err != nil || !strings.HasPrefix(p1, "pid=") {
		t.Fatalf("primera llamada = (%q, %v)", p1, err)
	}
	p2, err := tr.Transcribe(context.Background(), make([]int16, 160), 16000)
	if err != nil || p2 != p1 {
		t.Fatalf("segunda llamada debe reutilizar proceso: p1=%q p2=%q err=%v", p1, p2, err)
	}
	// Tras vencer IdleTimeout el servidor debe haberse detenido y la siguiente llamada arranca otro PID.
	time.Sleep(400 * time.Millisecond)
	p3, err := tr.Transcribe(context.Background(), make([]int16, 160), 16000)
	if err != nil || !strings.HasPrefix(p3, "pid=") || p3 == p1 {
		t.Fatalf("tras inactividad debe arrancar nuevo proceso: p1=%q p3=%q err=%v", p1, p3, err)
	}
	pid3, err := strconv.Atoi(strings.TrimPrefix(p3, "pid="))
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.Close(); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid3, 0); err == nil {
		t.Fatalf("Close() debía detener el subproceso pid=%d", pid3)
	}
}
