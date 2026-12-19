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

// TrackRef es una pista de audio emparejada con un segmento de video:
// Paths son los segmentos de audio que se solapan con él (un segmento de audio
// puede aparecer en dos SegmentRef consecutivos en un borde), Start el inicio
// del primero (cero si no hay audio) y Covered si el audio cubre el segmento
// completo. Title es el nombre visible de la pista en el mp4.
type TrackRef struct {
	Name    string
	Title   string
	Paths   []string
	Start   time.Time
	Covered bool
}

// SegmentRef es lo mínimo que el extractor necesita de cada segmento.
// AudioExpected marca las referencias de la captura nueva, que siempre
// levanta segmentadores de audio: si falta el audio no se degrada en silencio
// a video solo. Las referencias legacy/sintéticas sin esta bandera conservan
// el respaldo de video solo cuando no hay audio.
// Tracks lleva las pistas de audio separadas (escritorio, micrófono, Discord).
// AudioPaths/AudioStart/AudioCovered son el formato de pista única anterior y
// siguen soportados cuando Tracks está vacío.
type SegmentRef struct {
	Path          string
	Tracks        []TrackRef
	AudioPaths    []string
	AudioStart    time.Time
	AudioCovered  bool
	AudioExpected bool
	Start         time.Time
	Duration      time.Duration
}

// DefaultTrackTitle da el nombre visible de una pista por identificador.
func DefaultTrackTitle(name string) string {
	switch name {
	case "escritorio":
		return "Escritorio"
	case "micro":
		return "Micrófono Principal"
	case "discord":
		return "Discord"
	case "":
		return ""
	default:
		return name
	}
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

	// Pistas: si los segmentos traen Tracks, se muxean como pistas de audio
	// separadas; si no, se cae al formato de pista única (AudioPaths legacy).
	multiTrack := false
	for _, s := range chosen {
		if len(s.Tracks) > 0 {
			multiTrack = true
			break
		}
	}

	// Cobertura de audio y listas de segmentos por pista, en el orden recibido.
	type trackPlan struct {
		name    string
		title   string
		paths   []string
		start   time.Time
		covered bool
	}
	var plans []trackPlan
	if multiTrack {
		order := []string{}
		byName := map[string]*trackPlan{}
		for _, s := range chosen {
			for _, tr := range s.Tracks {
				p, ok := byName[tr.Name]
				if !ok {
					p = &trackPlan{name: tr.Name, title: tr.Title, covered: true}
					if p.title == "" {
						p.title = DefaultTrackTitle(tr.Name)
					}
					byName[tr.Name] = p
					order = append(order, tr.Name)
				}
				if !tr.Covered {
					p.covered = false
				}
				if p.start.IsZero() && len(tr.Paths) > 0 {
					p.start = tr.Start
				}
				for _, path := range tr.Paths {
					if len(p.paths) > 0 && p.paths[len(p.paths)-1] == path {
						continue
					}
					p.paths = append(p.paths, path)
				}
			}
		}
		for _, name := range order {
			p := byName[name]
			// Una pista sin ningún tramo de audio no tiene nada que muxear; si
			// era requerida (covered=false) la extracción falla.
			if !p.covered {
				return fmt.Errorf("%w: falta audio en la pista %q", ErrWindowNotCovered, p.name)
			}
			if len(p.paths) == 0 {
				continue
			}
			plans = append(plans, *p)
		}
	} else {
		audioExpected := false
		hasAudio := 0
		for _, s := range chosen {
			if s.AudioExpected {
				audioExpected = true
			}
			if len(s.AudioPaths) > 0 {
				hasAudio++
			}
		}
		if audioExpected || hasAudio > 0 {
			for _, s := range chosen {
				if !s.AudioCovered {
					return fmt.Errorf("%w: falta audio en el segmento %s", ErrWindowNotCovered, s.Path)
				}
			}
		}
		if hasAudio > 0 {
			p := trackPlan{name: "", covered: true, start: chosen[0].AudioStart}
			for _, s := range chosen {
				if p.start.IsZero() && len(s.AudioPaths) > 0 {
					p.start = s.AudioStart
				}
				for _, path := range s.AudioPaths {
					if len(p.paths) > 0 && p.paths[len(p.paths)-1] == path {
						continue
					}
					p.paths = append(p.paths, path)
				}
			}
			plans = append(plans, p)
		}
	}

	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return fmt.Errorf("crear carpeta de clips: %w", err)
	}
	listFile, err := createConcatList(filepath.Dir(outPath), videoPaths(chosen))
	if err != nil {
		return err
	}
	defer os.Remove(listFile)
	var audioListFiles []string
	for _, p := range plans {
		lf, err := createConcatList(filepath.Dir(outPath), p.paths)
		if err != nil {
			for _, f := range audioListFiles {
				os.Remove(f)
			}
			return err
		}
		audioListFiles = append(audioListFiles, lf)
		defer os.Remove(lf)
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
	// completos que cubren la ventana, ambas pistas nacen alineadas y la ventana
	// queda entera contenida, redondeada a límites de segmento.
	args := []string{"-hide_banner", "-loglevel", "error", "-y",
		"-f", "concat", "-safe", "0", "-i", listFile}
	for _, lf := range audioListFiles {
		args = append(args, "-f", "concat", "-safe", "0", "-i", lf)
	}
	if len(plans) == 0 {
		args = append(args, "-c", "copy", "-movflags", "+faststart", tmpPath)
	} else {
		args = append(args, "-map", "0:v")
		for i := range plans {
			args = append(args, "-map", fmt.Sprintf("%d:a", i+1))
		}
		// Alineación A/V por pista: head = V0-A0 es cuánto empieza el audio
		// antes que el video elegido. Redondeo a ms (≤0,5 ms de error), único
		// formato entero que acepta adelay.
		v0 := chosen[0].Start
		vend := chosen[len(chosen)-1].End()
		span := vend.Sub(v0)
		for i, p := range plans {
			head := v0.Sub(p.start)
			var afilter string
			if head >= 0 {
				afilter = fmt.Sprintf("atrim=start=%.3f:end=%.3f,asetpts=PTS-STARTPTS", head.Seconds(), (head + span).Seconds())
			} else {
				delayMS := int((-head).Round(time.Millisecond) / time.Millisecond)
				afilter = fmt.Sprintf("adelay=%d:all=1,atrim=end=%.3f,asetpts=PTS-STARTPTS", delayMS, span.Seconds())
			}
			args = append(args, fmt.Sprintf("-filter:a:%d", i), afilter)
			if title := p.title; title != "" {
				args = append(args,
					fmt.Sprintf("-metadata:s:a:%d", i), "title="+title,
					fmt.Sprintf("-metadata:s:a:%d", i), "handler_name="+title)
			}
		}
		args = append(args, "-c:v", "copy", "-c:a", "aac", "-b:a", "128k",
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

func videoPaths(chosen []SegmentRef) []string {
	paths := make([]string, len(chosen))
	for i, s := range chosen {
		paths[i] = s.Path
	}
	return paths
}

func createConcatList(dir string, paths []string) (string, error) {
	listFile, err := os.CreateTemp(dir, ".concat-*.txt")
	if err != nil {
		return "", fmt.Errorf("crear lista concat: %w", err)
	}
	for _, path := range paths {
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
