package voice

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"os/exec"
	"strings"
	"time"

	"github.com/loonbac/ressy-clips/internal/grammar"
)

// DefaultSampleRate es la frecuencia del camino de voz (16 kHz mono).
const DefaultSampleRate = 16000

// FrameSamples son los samples de un frame de 20 ms a 16 kHz.
const FrameSamples = 320

// Transcriber convierte un enunciado en texto. La implementación es whisper.cpp
// por subproceso (ver whisper.go); ninguna ruta de voz usa red.
type Transcriber interface {
	Transcribe(ctx context.Context, samples []int16, sampleRate int) (string, error)
}

// NoPromptTranscriber es la segunda pasada que confirma una orden candidata
// sin el prompt de sesgo (anti-alucinación en audio ambiguo, p. ej. tarareos).
type NoPromptTranscriber interface {
	TranscribeNoPrompt(ctx context.Context, samples []int16, sampleRate int) (string, error)
}

// AudioFrames captura el micrófono con ffmpeg (pulse → s16le 16 kHz) y emite
// frames de 20 ms. Cerrar el contexto mata el proceso y cierra el canal.
func AudioFrames(ctx context.Context, ffmpegBin, micSource string) (<-chan []int16, error) {
	cmd := exec.CommandContext(ctx, ffmpegBin, "-hide_banner", "-loglevel", "error",
		"-f", "pulse", "-i", micSource, "-ac", "1", "-ar", "16000", "-f", "s16le", "pipe:1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("pipe de audio: %w", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("arrancar captura de micrófono (%s): %w", micSource, err)
	}
	frames := make(chan []int16, 100)
	go func() {
		defer close(frames)
		defer func() {
			waitErr := cmd.Wait()
			if ctx.Err() == nil {
				// Muerte no ordenada: nombrarla con el stderr de ffmpeg, para
				// que una fuente pulse mala no parezca un cierre intencional.
				log.Printf("captura de micrófono (%s) terminó: %v; stderr: %s", micSource, waitErr, strings.TrimSpace(stderr.String()))
			}
		}()
		raw := make([]byte, FrameSamples*2)
		for {
			if _, err := io.ReadFull(stdout, raw); err != nil {
				return
			}
			frame := make([]int16, FrameSamples)
			for i := range frame {
				frame[i] = int16(binary.LittleEndian.Uint16(raw[i*2:]))
			}
			select {
			case frames <- frame:
			case <-ctx.Done():
				return
			}
		}
	}()
	return frames, nil
}

// Run segmenta los frames, transcribe cada enunciado terminado y avisa con el
// instante de fin del enunciado (no el de fin de la transcripción): la ventana
// del clip debe cerrar cuando el usuario deja de hablar.
func Run(ctx context.Context, frames <-chan []int16, tr Transcriber, onUtterance func(end time.Time, transcript string)) {
	seg := NewSegmenter(DefaultSampleRate)
	for {
		select {
		case <-ctx.Done():
			return
		case frame, ok := <-frames:
			if !ok {
				return
			}
			utt, done := seg.Process(frame)
			if !done {
				continue
			}
			// La transcripción va en su propia goroutine: Run sigue drenando
			// frames y segmentando. `end` se toma al terminar el enunciado,
			// antes de transcribir, para que la ventana del clip cierre
			// cuando el usuario dejó de hablar y no al llegar el texto.
			end := time.Now()
			go func(samples []int16, end time.Time) {
				normalizeUtterance(samples) // nivel parejo lejos/cerca del micrófono, sin recortar
				text, err := tr.Transcribe(ctx, samples, DefaultSampleRate)
				if err != nil {
					log.Printf("transcripción: %v", err)
					return
				}
				// Anti-alucinación: si con prompt hay una orden plausible, solo
				// se acepta si sin prompt también se confirma (tararear a veces
				// hace oír «Ressy, clipea…» donde solo hay música).
				if _, perr := grammar.Parse(text, 30*time.Second, 5*time.Minute); perr == nil {
					if np, ok := tr.(NoPromptTranscriber); ok {
						vtext, verr := np.TranscribeNoPrompt(ctx, samples, DefaultSampleRate)
						if verr != nil {
							log.Printf("verificación sin prompt: %v", verr)
							return
						}
						if _, verr2 := grammar.Parse(vtext, 30*time.Second, 5*time.Minute); verr2 != nil {
							log.Printf("orden no confirmada sin prompt (%v), descartada: %q / %q", verr2, text, vtext)
							return
						}
						text = vtext
					}
				}
				log.Printf("transcripción: %q", text)
				onUtterance(end, text)
			}(utt, end)
		}
	}
}
