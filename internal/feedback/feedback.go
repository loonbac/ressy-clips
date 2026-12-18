// Package feedback avisa al usuario sin UI: notificación de escritorio y tono
// corto al detectar la orden y al terminar el clip.
package feedback

import (
	"context"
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

func toneArgs(kind Kind) []string {
	switch kind {
	case Success: // dos tonos ascendentes: terminado
		return []string{"-hide_banner", "-loglevel", "error",
			"-f", "lavfi", "-i", "sine=frequency=659.25:duration=0.09",
			"-f", "lavfi", "-i", "sine=frequency=987.77:duration=0.14",
			"-filter_complex", "[0:a][1:a]concat=n=2:v=0:a=1,volume=0.35[a]",
			"-map", "[a]", "-f", "pulse", "default"}
	case Error: // tono bajo y largo: falló
		return []string{"-hide_banner", "-loglevel", "error",
			"-f", "lavfi", "-i", "sine=frequency=160:duration=0.25",
			"-af", "volume=0.5", "-f", "pulse", "default"}
	default: // Detection: un blip corto y agudo: te oí
		return []string{"-hide_banner", "-loglevel", "error",
			"-f", "lavfi", "-i", "sine=frequency=880:duration=0.12",
			"-af", "volume=0.35", "-f", "pulse", "default"}
	}
}

// Beep suena el indicativo del momento con ffmpeg (dependencia ya existente).
func Beep(ctx context.Context, ffmpegBin string, kind Kind) error {
	out, err := exec.CommandContext(ctx, ffmpegBin, toneArgs(kind)...).CombinedOutput()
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
