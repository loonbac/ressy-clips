// Package feedback avisa al usuario sin UI: notificación de escritorio y tono
// corto al detectar la orden y al terminar el clip.
package feedback

import (
	"bytes"
	"context"
	"embed"
	"fmt"
	"os/exec"
	"strings"
)

// Kind distingue los momentos que se anuncian.
type Kind int

const (
	// Detection: la frase se reconoció y el clip se está extrayendo.
	Detection Kind = iota
	// Success: el clip quedó guardado.
	Success
	// Error: la extracción falló después de detectar la frase.
	Error
)

// Notify muestra una notificación del sistema con notify-send.
func Notify(ctx context.Context, title, body string) error {
	out, err := exec.CommandContext(ctx, "notify-send", "-a", "ressy-clips", "-i", "camera", "-u", "normal", title, body).CombinedOutput()
	if err != nil {
		return fmt.Errorf("notify-send: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Efectos WAV sintetizados con parciales y decaimiento (estilo UI moderna),
// incrustados para que el binario sea autónomo: detection (pop/pluck «te oí»),
// success (carillón ascendente de dos notas) y error (pulso bajo descendente).
//
//go:embed sounds/detection.wav sounds/success.wav sounds/error.wav
var soundsFS embed.FS

func soundFile(kind Kind) string {
	switch kind {
	case Success:
		return "sounds/success.wav"
	case Error:
		return "sounds/error.wav"
	default:
		return "sounds/detection.wav"
	}
}

func soundData(kind Kind) ([]byte, error) {
	data, err := soundsFS.ReadFile(soundFile(kind))
	if err != nil {
		return nil, fmt.Errorf("leer sonido %s: %w", soundFile(kind), err)
	}
	return data, nil
}

func playArgs() []string {
	return []string{"-hide_banner", "-loglevel", "error", "-i", "pipe:0", "-f", "pulse", "default"}
}

// Beep reproduce el WAV incrustado del momento redirigiéndolo a ffmpeg
// (dependencia ya existente) por su stdin.
func Beep(ctx context.Context, ffmpegBin string, kind Kind) error {
	data, err := soundData(kind)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, ffmpegBin, playArgs()...)
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("tono: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Announce envía notificación y tono a la vez sin bloquear al llamante
// (pensado para lanzarse en su propia goroutine). Devuelve el primer error
// para registrarlo; la falta de uno no impide el otro.
func Announce(ctx context.Context, ffmpegBin string, kind Kind, title, body string) error {
	nerr := Notify(ctx, title, body)
	berr := Beep(ctx, ffmpegBin, kind)
	if nerr != nil {
		return nerr
	}
	return berr
}
