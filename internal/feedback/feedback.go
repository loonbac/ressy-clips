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

// Un solo WAV para todo el proceso detección→clip guardado: detectar y tener
// éxito son el mismo proceso y se anuncia una sola vez, al completar. Sintetizado
// con parciales y decaimiento largo con margen final (fundido a cero + cola),
// para que no se corte en seco. Incrustado para que el binario sea autónomo.
// Detection solo muestra notificación (aviso inmediato sin sonido) y Error no
// suena: solo notificación.
//
//go:embed sounds/clip.wav
var soundsFS embed.FS

func beepFile(kind Kind) (string, bool) {
	if kind == Success {
		return "sounds/clip.wav", true
	}
	return "", false
}

func soundData(kind Kind) ([]byte, error) {
	file, ok := beepFile(kind)
	if !ok {
		return nil, nil
	}
	data, err := soundsFS.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("leer sonido %s: %w", file, err)
	}
	return data, nil
}

func playArgs() []string {
	return []string{"-hide_banner", "-loglevel", "error", "-i", "pipe:0", "-f", "pulse", "default"}
}

// Beep reproduce el único WAV del proceso (solo en Success) redirigiéndolo a
// ffmpeg (dependencia ya existente) por su stdin.
func Beep(ctx context.Context, ffmpegBin string, kind Kind) error {
	if _, ok := beepFile(kind); !ok {
		return nil
	}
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
