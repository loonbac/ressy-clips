// Package clips extrae un clip de la línea de tiempo de segmentos por remux
// (stream copy): no recodifica nada.
package clips

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

var (
	ErrBeforeRetention = errors.New("la ventana pedida precede a lo retenido en disco")
	ErrNoSegments      = errors.New("no hay segmentos para la ventana pedida")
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

	offset := windowStart.Sub(chosen[0].Start).Seconds()
	args := []string{"-hide_banner", "-loglevel", "error", "-y",
		"-f", "concat", "-safe", "0", "-i", listFile.Name(),
		"-ss", strconv.FormatFloat(offset, 'f', 3, 64),
		"-t", strconv.FormatFloat(duration.Seconds(), 'f', 3, 64),
		"-c", "copy", "-movflags", "+faststart", outPath}
	out, err := exec.CommandContext(ctx, ffmpegBin, args...).CombinedOutput()
	if err != nil {
		os.Remove(outPath)
		return fmt.Errorf("ffmpeg remux: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
