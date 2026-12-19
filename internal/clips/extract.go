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
	Path      string
	AudioPath string
	Start     time.Time
	Duration  time.Duration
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

	// Cobertura de audio: si algún segmento elegido tiene audio, todos deben
	// tenerlo; un hueco de audio no se rellena en silencio.
	hasAudio := 0
	for _, s := range chosen {
		if s.AudioPath != "" {
			hasAudio++
		}
	}
	if hasAudio > 0 && hasAudio < len(chosen) {
		for _, s := range chosen {
			if s.AudioPath == "" {
				return fmt.Errorf("%w: falta audio en el segmento %s", ErrWindowNotCovered, s.Path)
			}
		}
	}

	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return fmt.Errorf("crear carpeta de clips: %w", err)
	}
	listFile, err := createConcatList(filepath.Dir(outPath), chosen, false)
	if err != nil {
		return err
	}
	defer os.Remove(listFile)
	var audioListFile string
	if hasAudio > 0 {
		audioListFile, err = createConcatList(filepath.Dir(outPath), chosen, true)
		if err != nil {
			return err
		}
		defer os.Remove(audioListFile)
	}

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

	// Sin -ss ni -t: con -ss de salida el video conservaba el pts del primer
	// keyframe (empieza en 3,514 s) mientras el audio se rebaseaba a 0 (inicio
	// congelado y A/V desincronizado); con -ss de entrada el corte arranca en
	// el keyframe previo y puede perder el final. Concatenando los segmentos
	// completos que cubren la ventana, ambas pistas nacen alineadas (medido:
	// video=0,000 audio=0,020) y la ventana queda entera contenida, redondeada
	// a límites de segmento (<=1 segmento extra por lado; 2 s por defecto).
	args := []string{"-hide_banner", "-loglevel", "error", "-y",
		"-f", "concat", "-safe", "0", "-i", listFile}
	if audioListFile != "" {
		args = append(args, "-f", "concat", "-safe", "0", "-i", audioListFile,
			"-map", "0:v", "-map", "1:a", "-c", "copy",
			"-movflags", "+faststart", tmpPath)
	} else {
		args = append(args, "-map", "0:v", "-c", "copy",
			"-movflags", "+faststart", tmpPath)
	}
	out, err := exec.CommandContext(ctx, ffmpegBin, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("ffmpeg remux: %w: %s", err, strings.TrimSpace(string(out)))
	}
	if err := copyFile(tmpPath, outPath); err != nil {
		os.Remove(outPath)
		return err
	}
	return nil
}

func createConcatList(dir string, chosen []SegmentRef, audio bool) (string, error) {
	listFile, err := os.CreateTemp(dir, ".concat-*.txt")
	if err != nil {
		return "", fmt.Errorf("crear lista concat: %w", err)
	}
	for _, s := range chosen {
		path := s.Path
		if audio {
			path = s.AudioPath
		}
		esc := strings.ReplaceAll(path, "'", `'\''`)
		fmt.Fprintf(listFile, "file '%s'\n", esc)
	}
	if err := listFile.Close(); err != nil {
		os.Remove(listFile.Name())
		return "", fmt.Errorf("cerrar lista concat: %w", err)
	}
	return listFile.Name(), nil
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
