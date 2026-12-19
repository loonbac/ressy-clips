// Package feedback avisa al usuario sin UI: notificación de escritorio y tono
// corto al detectar la orden y al terminar el clip.
package feedback

import (
	"bytes"
	"context"
	"embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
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
	out, err := exec.CommandContext(ctx, "notify-send", "-a", "ressy-clips", "-i", iconPath(), "-u", "normal", title, body).CombinedOutput()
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
//go:embed sounds/clip.wav icon.png
var soundsFS embed.FS

// iconPath materializa el icono incrustado (personaje tras chroma, 512×512 con
// transparencia) en la caché del usuario para pasarlo a notify-send por ruta.
func iconPath() string {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "camera"
	}
	path := filepath.Join(cache, "ressy-clips", "icon.png")
	// Sin atajo por existencia: se reescribe desde el asset incrustado para
	// que una caché vieja/corrupta no sobreviva a las actualizaciones.
	data, err := soundsFS.ReadFile("icon.png")
	if err != nil {
		return "camera"
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "camera"
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return "camera"
	}
	if err := os.Rename(tmp, path); err != nil {
		return "camera"
	}
	return path
}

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

func playArgs(volume int) []string {
	return []string{"-hide_banner", "-loglevel", "error", "-i", "pipe:0", "-af", fmt.Sprintf("volume=%.2f", float64(volume)/100), "-f", "pulse", "default"}
}

var clipPathCache = sync.OnceValues(func() (string, error) {
	data, err := soundData(Success)
	if err != nil {
		return "", err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	path := filepath.Join(cache, "ressy-clips", "clip.wav")
	// Igual que el icono: reescribir siempre desde el asset incrustado.
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		return "", err
	}
	return path, nil
})

// Beep reproduce el único WAV del proceso (solo en Success). Prefiere pw-play
// (PipeWire directo: en el servicio de usuario no depende del servidor Pulse
// ni de su variable de entorno) y cae a ffmpeg por stdin si no está.
func Beep(ctx context.Context, ffmpegBin string, kind Kind, volume int) error {
	if _, ok := beepFile(kind); !ok {
		return nil
	}
	if volume < 0 {
		volume = 0
	}
	if volume > 100 {
		volume = 100
	}
	if pwplay, err := exec.LookPath("pw-play"); err == nil {
		if path, err := clipPathCache(); err == nil {
			if out, err := exec.CommandContext(ctx, pwplay, "--volume", fmt.Sprintf("%.2f", float64(volume)/100), path).CombinedOutput(); err == nil {
				return nil
			} else {
				_ = out // se intenta el respaldo con ffmpeg
			}
		}
	}
	data, err := soundData(kind)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, ffmpegBin, playArgs(volume)...)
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
func Announce(ctx context.Context, ffmpegBin string, kind Kind, title, body string, volume int) error {
	nerr := Notify(ctx, title, body)
	berr := Beep(ctx, ffmpegBin, kind, volume)
	if nerr != nil {
		return nerr
	}
	return berr
}
