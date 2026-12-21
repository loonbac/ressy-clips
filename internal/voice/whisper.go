package voice

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ErrASRDisabled indica que falta el binario o el modelo de whisper.cpp.
var ErrASRDisabled = fmt.Errorf("ASR no configurado: falta whisper-cli o el modelo")

// WhisperTranscriber ejecuta whisper-server (residente en 127.0.0.1) con
// respaldo automático a whisper-cli si el servidor no está disponible o falla.
type WhisperTranscriber struct {
	Bin          string
	ServerBin    string        // binario whisper-server; vacío = busca junto a Bin o en PATH
	IdleTimeout  time.Duration // inactividad antes de apagar whisper-server (0 = 5m; <0 = desactiva servidor)
	Model        string
	ConfirmModel string // modelo para pasadas de confirmación; vacío = small por defecto si existe, si no el principal
	VADModel     string // modelo Silero VAD de whisper-cli; vacío = DefaultVADModelPath() si existe
	Lang         string
	Prompt       string
	Timeout      time.Duration

	srvOnce sync.Once
	srv     *whisperServer
}

// DefaultPrompt sesga al decodificador hacia el vocabulario mínimo de órdenes:
// suficiente para la palabra de activación y el verbo de clip sin inducir
// alucinaciones de frases completas sobre audio ambiguo.
const DefaultPrompt = "Ressy, clipea, clip."

// NewWhisperTranscriber valida binario y modelo antes de arrancar nada.
func NewWhisperTranscriber(bin, model, lang string, timeout time.Duration) (*WhisperTranscriber, error) {
	if model == "" {
		return nil, fmt.Errorf("%w (sin -whisper-model)", ErrASRDisabled)
	}
	if _, err := os.Stat(model); err != nil {
		return nil, fmt.Errorf("%w (modelo %s: %v)", ErrASRDisabled, model, err)
	}
	if _, err := exec.LookPath(bin); err != nil {
		return nil, fmt.Errorf("%w (binario %s: %v)", ErrASRDisabled, bin, err)
	}
	if lang == "" {
		lang = "es"
	}
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return &WhisperTranscriber{Bin: bin, Model: model, ConfirmModel: DefaultSmallModelPath(), VADModel: DefaultVADModelPath(), Lang: lang, Prompt: DefaultPrompt, Timeout: timeout}, nil
}

// Close detiene el proceso whisper-server residente si está activo.
func (w *WhisperTranscriber) Close() error {
	if w == nil {
		return nil
	}
	w.srvOnce.Do(func() { w.srv = newWhisperServer() })
	w.srv.close()
	return nil
}

func (w *WhisperTranscriber) idleTimeout() time.Duration {
	if w.IdleTimeout == 0 {
		return defaultServerIdleTimeout
	}
	return w.IdleTimeout
}

func (w *WhisperTranscriber) transcribeViaServer(ctx context.Context, wav []byte, prompt, model, vadPath string) (string, bool) {
	if w.IdleTimeout < 0 {
		return "", false
	}
	srvBin := resolveWhisperServerBin(w.Bin, w.ServerBin)
	if srvBin == "" {
		return "", false
	}
	w.srvOnce.Do(func() { w.srv = newWhisperServer() })
	baseURL, err := w.srv.ensureRunning(ctx, srvBin, model, w.Lang, vadPath, w.idleTimeout())
	if err != nil {
		log.Printf("whisper-server no disponible (%v): usando whisper-cli", err)
		return "", false
	}
	text, err := w.srv.infer(ctx, baseURL, wav, prompt)
	if err != nil {
		log.Printf("whisper-server error (%v): reiniciando y cayendo a whisper-cli", err)
		w.srv.stop()
		return "", false
	}
	return text, true
}

func writeWAV(samples []int16, sampleRate int) []byte {
	var buf bytes.Buffer
	dataSize := len(samples) * 2
	// RIFF/WAVE PCM16 mono.
	buf.WriteString("RIFF")
	binary.Write(&buf, binary.LittleEndian, uint32(36+dataSize))
	buf.WriteString("WAVEfmt ")
	binary.Write(&buf, binary.LittleEndian, uint32(16))
	binary.Write(&buf, binary.LittleEndian, uint16(1)) // PCM
	binary.Write(&buf, binary.LittleEndian, uint16(1)) // mono
	binary.Write(&buf, binary.LittleEndian, uint32(sampleRate))
	binary.Write(&buf, binary.LittleEndian, uint32(sampleRate*2))
	binary.Write(&buf, binary.LittleEndian, uint16(2))
	binary.Write(&buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	binary.Write(&buf, binary.LittleEndian, uint32(dataSize))
	for _, s := range samples {
		binary.Write(&buf, binary.LittleEndian, uint16(s))
	}
	return buf.Bytes()
}

func (w *WhisperTranscriber) args(wavPath, prefix, prompt, model string) []string {
	return w.argsWithVAD(wavPath, prefix, prompt, model, w.vadModel())
}

func (w *WhisperTranscriber) argsWithVAD(wavPath, prefix, prompt, model, vadPath string) []string {
	args := []string{"-m", model, "-f", wavPath, "-l", w.Lang, "-t", "2", "-nt", "-np", "-otxt", "-of", prefix}
	if prompt != "" {
		args = append(args, "--prompt", prompt)
	}
	if vadPath != "" {
		args = append(args, "--vad", "-vm", vadPath, "-vt", "0.50", "-vspd", "250", "-vsd", "100", "-vp", "30")
	}
	return args
}

// vadModel devuelve la ruta del modelo Silero VAD si es un archivo regular no
// vacío. Si VADModel viene configurado explícitamente, solo se usa esa ruta
// (no cae al default si falta).
func (w *WhisperTranscriber) vadModel() string {
	path := w.VADModel
	if path == "" {
		path = DefaultVADModelPath()
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return ""
	}
	return path
}

// Transcribe escribe el enunciado como WAV temporal y ejecuta whisper-cli
// con el prompt de sesgo (sensible a voz deformada, propenso a alucinar
// órdenes en audio ambiguo como tarareos: por eso existe la verificación).
func (w *WhisperTranscriber) Transcribe(ctx context.Context, samples []int16, sampleRate int) (string, error) {
	return w.transcribe(ctx, samples, sampleRate, w.Prompt, w.Model)
}

// NeutralPrompt es el contexto sin órdenes: transcribe sin sesgar hacia el
// vocabulario de clips, para confirmar candidatas (anti-alucinación).
const NeutralPrompt = "Esto es una conversación en español sobre videojuegos."

// TranscribeNoPrompt transcribe sin ningún prompt: tercera pasada de
// confirmación para la votación anti-alucinación.
func (w *WhisperTranscriber) TranscribeNoPrompt(ctx context.Context, samples []int16, sampleRate int) (string, error) {
	return w.transcribe(ctx, samples, sampleRate, "", w.confirmModel())
}

// TranscribeNeutral transcribe con el prompt neutro (confirmación).
func (w *WhisperTranscriber) TranscribeNeutral(ctx context.Context, samples []int16, sampleRate int) (string, error) {
	return w.transcribe(ctx, samples, sampleRate, NeutralPrompt, w.confirmModel())
}

// confirmModel elige el modelo de las pasadas sin sesgo: el small si ya está
// descargado; mientras baja en segundo plano, el principal.
func (w *WhisperTranscriber) confirmModel() string {
	candidates := []string{w.ConfirmModel, DefaultSmallModelPath()}
	for _, path := range candidates {
		if path != "" {
			if _, err := os.Stat(path); err == nil {
				return path
			}
		}
	}
	return w.Model
}

// whisperEnv acota los hilos de BLAS/OpenMP al mismo tope que `-t 2` para que,
// si whisper-cli cae a CPU (sin GPU Vulkan), no sature más núcleos de los pedidos.
func whisperEnv(base []string) []string {
	hasOpenBLAS, hasOMP := false, false
	for _, kv := range base {
		if strings.HasPrefix(kv, "OPENBLAS_NUM_THREADS=") {
			hasOpenBLAS = true
		} else if strings.HasPrefix(kv, "OMP_NUM_THREADS=") {
			hasOMP = true
		}
	}
	out := make([]string, len(base), len(base)+2)
	copy(out, base)
	if !hasOpenBLAS {
		out = append(out, "OPENBLAS_NUM_THREADS=2")
	}
	if !hasOMP {
		out = append(out, "OMP_NUM_THREADS=2")
	}
	return out
}

func (w *WhisperTranscriber) transcribe(parentCtx context.Context, samples []int16, sampleRate int, prompt, model string) (string, error) {
	timeout := w.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	wav := writeWAV(samples, sampleRate)
	vadPath := w.vadModel()
	srvCtx, srvCancel := context.WithTimeout(parentCtx, timeout)
	srvText, ok := w.transcribeViaServer(srvCtx, wav, prompt, model, vadPath)
	srvCancel()
	if ok {
		return srvText, nil
	}
	if parentCtx.Err() != nil {
		return "", parentCtx.Err()
	}
	ctx, cancel := context.WithTimeout(parentCtx, timeout)
	defer cancel()
	dir, err := os.MkdirTemp("", "ressy-clips-asr-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	wavPath := filepath.Join(dir, "utt.wav")
	if err := os.WriteFile(wavPath, wav, 0o600); err != nil {
		return "", err
	}
	prefix := filepath.Join(dir, "utt")
	args := w.argsWithVAD(wavPath, prefix, prompt, model, vadPath)
	cmd := exec.CommandContext(ctx, w.Bin, args...)
	cmd.Env = whisperEnv(os.Environ())
	out, err := cmd.CombinedOutput()
	if err != nil && vadPath != "" && ctx.Err() == nil {
		// Respaldo si el binario whisper-cli no soporta --vad o el archivo VAD
		// está dañado: reintenta una vez sin flags VAD.
		args = w.argsWithVAD(wavPath, prefix, prompt, model, "")
		cmd = exec.CommandContext(ctx, w.Bin, args...)
		cmd.Env = whisperEnv(os.Environ())
		out, err = cmd.CombinedOutput()
	}
	if err != nil {
		return "", fmt.Errorf("whisper-cli: %w: %s", err, strings.TrimSpace(string(out)))
	}
	text, err := os.ReadFile(prefix + ".txt")
	if err != nil {
		return "", fmt.Errorf("salida de whisper-cli: %w", err)
	}
	return strings.TrimSpace(string(text)), nil
}
