// Package clips extrae un clip de la línea de tiempo de segmentos por remux
// (stream copy): no recodifica nada.
package clips

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

var (
	ErrBeforeRetention  = errors.New("la ventana pedida precede a lo retenido en disco")
	ErrNoSegments       = errors.New("no hay segmentos para la ventana pedida")
	ErrInvalidDuration  = errors.New("duración de clip no válida")
	ErrWindowNotCovered = errors.New("los segmentos no cubren toda la ventana pedida")
)

// SegmentRef es lo mínimo que el extractor necesita de cada segmento.
type SegmentRef struct {
	Path     string
	Start    time.Time
	Duration time.Duration
}

// End devuelve el fin del segmento.
func (s SegmentRef) End() time.Time { return s.Start.Add(s.Duration) }

// Extract escribe en outPath los duration segundos que terminan en end,
// concatenando por copia los segmentos que cubren la ventana. Si la ventana
// empieza antes de lo retenido, falla con ErrBeforeRetention y no deja archivo.
func Extract(ctx context.Context, ffmpegBin string, segments []SegmentRef, end time.Time, duration time.Duration, outPath string) error {
	if duration <= 0 {
		return ErrInvalidDuration
	}
	if len(segments) == 0 {
		return ErrNoSegments
	}
	sorted := make([]SegmentRef, len(segments))
	copy(sorted, segments)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Start.Before(sorted[j].Start) })

	windowStart := end.Add(-duration)
	if windowStart.Before(sorted[0].Start) {
		return fmt.Errorf("%w: retenido desde %s", ErrBeforeRetention, sorted[0].Start.Format("15:04:05"))
	}
	var chosen []SegmentRef
	for _, s := range sorted {
		if s.End().After(windowStart) && s.Start.Before(end) {
			chosen = append(chosen, s)
		}
	}
	if len(chosen) == 0 {
		return ErrNoSegments
	}
	// Cobertura completa: la ventana entera debe estar contenida sin huecos.
	// Un clip corto o empalmado en silencio es peor que un error nombrado.
	if chosen[0].Start.After(windowStart) {
		return fmt.Errorf("%w: empieza en %s, la ventana en %s", ErrWindowNotCovered, chosen[0].Start.Format("15:04:05"), windowStart.Format("15:04:05"))
	}
	for i := 1; i < len(chosen); i++ {
		if chosen[i].Start.After(chosen[i-1].End().Add(time.Second)) {
			return fmt.Errorf("%w: hueco entre %s y %s", ErrWindowNotCovered, chosen[i-1].Path, chosen[i].Path)
		}
	}
	if chosen[len(chosen)-1].End().Before(end.Add(-250 * time.Millisecond)) {
		return fmt.Errorf("%w: lo retenido termina en %s, la ventana en %s", ErrWindowNotCovered, chosen[len(chosen)-1].End().Format("15:04:05"), end.Format("15:04:05"))
	}

	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return fmt.Errorf("crear carpeta de clips: %w", err)
	}
	listFile, err := os.CreateTemp(filepath.Dir(outPath), ".concat-*.txt")
	if err != nil {
		return fmt.Errorf("crear lista concat: %w", err)
	}
	defer os.Remove(listFile.Name())
	for _, s := range chosen {
		esc := strings.ReplaceAll(s.Path, "'", `'\''`)
		fmt.Fprintf(listFile, "file '%s'\n", esc)
	}
	listFile.Close()

	// El mp4 se escribe primero en un temporal local: el muxer busca atrás al
	// cerrar (faststart) y eso falla con «Illegal seek» si el destino es un
	// montaje FUSE (p. ej. rclone montando Google Drive). Tras el remux se
	// copia en secuencia al destino final.
	tmpFile, err := os.CreateTemp("", ".ressy-clip-*.mp4")
	if err != nil {
		return fmt.Errorf("crear temporal de clip: %w", err)
	}
	tmpPath := tmpFile.Name()
	tmpFile.Close()
	defer os.Remove(tmpPath)

	// Dos pasos: primero el concat entero a un único archivo y después el
	// recorte con -ss de entrada. Con -ss de salida sobre el concat, el video
	// conservaba el pts del primer keyframe (empieza, p. ej., en 3,514 s)
	// mientras el audio se rebaseaba a 0: clip congelado al abrir y A/V
	// desincronizado. Medido: en dos pasos ambas pistas empiezan en 0,000.
	wholeFile, err := os.CreateTemp("", ".ressy-whole-*.mkv")
	if err != nil {
		return fmt.Errorf("crear temporal concat: %w", err)
	}
	wholePath := wholeFile.Name()
	wholeFile.Close()
	defer os.Remove(wholePath)

	concatArgs := []string{"-hide_banner", "-loglevel", "error", "-y",
		"-f", "concat", "-safe", "0", "-i", listFile.Name(),
		"-c", "copy", wholePath}
	out, err := exec.CommandContext(ctx, ffmpegBin, concatArgs...).CombinedOutput()
	if err != nil {
		// Fallback sin intermedio (p. ej. ENOSPC en temporales): corte directo
		// sobre el concat. Las pistas pueden nacer desalineadas, pero hay clip.
		off := windowStart.Sub(chosen[0].Start).Seconds()
		direct := []string{"-hide_banner", "-loglevel", "error", "-y",
			"-f", "concat", "-safe", "0", "-i", listFile.Name(),
			"-ss", strconv.FormatFloat(off, 'f', 3, 64),
			"-t", strconv.FormatFloat(duration.Seconds(), 'f', 3, 64),
			"-c", "copy", "-movflags", "+faststart", tmpPath}
		if out2, err2 := exec.CommandContext(ctx, ffmpegBin, direct...).CombinedOutput(); err2 != nil {
			return fmt.Errorf("ffmpeg concat: %w: %s (directo: %v: %s)", err, strings.TrimSpace(string(out)), err2, strings.TrimSpace(string(out2)))
		}
		if err := copyFile(tmpPath, outPath); err != nil {
			os.Remove(outPath)
			return err
		}
		return nil
	}
	offset := windowStart.Sub(chosen[0].Start).Seconds()
	// El -ss de entrada arranca en el keyframe previo (<=0,5 s antes, GOP de
	// captura Framerate/2): se extiende 500 ms para no perder el final pedido.
	args := []string{"-hide_banner", "-loglevel", "error", "-y",
		"-ss", strconv.FormatFloat(offset, 'f', 3, 64), "-i", wholePath,
		"-t", strconv.FormatFloat((duration + 500*time.Millisecond).Seconds(), 'f', 3, 64),
		"-c", "copy", "-movflags", "+faststart", tmpPath}
	out, err = exec.CommandContext(ctx, ffmpegBin, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("ffmpeg remux: %w: %s", err, strings.TrimSpace(string(out)))
	}
	if err := copyFile(tmpPath, outPath); err != nil {
		os.Remove(outPath)
		return err
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("abrir temporal de clip: %w", err)
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return fmt.Errorf("crear clip destino: %w", err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return fmt.Errorf("copiar clip a destino: %w", err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("cerrar clip destino: %w", err)
	}
	return nil
}
