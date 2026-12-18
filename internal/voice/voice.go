package voice

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"os/exec"
	"time"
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

// AudioFrames captura el micrófono con ffmpeg (pulse → s16le 16 kHz) y emite
// frames de 20 ms. Cerrar el contexto mata el proceso y cierra el canal.
func AudioFrames(ctx context.Context, ffmpegBin, micSource string) (<-chan []int16, error) {
	cmd := exec.CommandContext(ctx, ffmpegBin, "-hide_banner", "-loglevel", "error",
		"-f", "pulse", "-i", micSource, "-ac", "1", "-ar", "16000", "-f", "s16le", "pipe:1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("pipe de audio: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("arrancar captura de micrófono (%s): %w", micSource, err)
	}
	frames := make(chan []int16, 100)
	go func() {
		defer close(frames)
		defer cmd.Wait()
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
			end := time.Now()
			text, err := tr.Transcribe(ctx, utt, DefaultSampleRate)
			if err != nil {
				log.Printf("transcripción: %v", err)
				continue
			}
			log.Printf("transcripción: %q", text)
			onUtterance(end, text)
		}
	}
}
