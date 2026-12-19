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

// ConfirmTranscriber aporta las pasadas de confirmación sin sesgo de órdenes
// (prompt neutro y sin prompt). El prompt principal alucina órdenes sobre
// audio ambiguo (carrasperas, tarareos); esas alucinaciones no se repiten en
// las pasadas sin sesgo, mientras que una orden real suele confirmarse en
// al menos una de las dos.
type ConfirmTranscriber interface {
	TranscribeNeutral(ctx context.Context, samples []int16, sampleRate int) (string, error)
	TranscribeNoPrompt(ctx context.Context, samples []int16, sampleRate int) (string, error)
}

const noWakeNearMissMaxDist = 26.0

// confirmNoWake acepta una orden sin wake de audio solo cuando la distancia de
// wake cae en la zona gris cercana (<26) y AMBOS verificadores sin sesgo
// (neutral y sin prompt) parsean con la misma duración que el primario.
// Devuelve el texto confirmado o "" si no se confirma.
func confirmNoWake(primaryText, neutralText, noPromptText string, wakeDist float64, def, max time.Duration) string {
	if wakeDist >= noWakeNearMissMaxDist {
		return ""
	}
	primary, err := grammar.Parse(primaryText, def, max)
	if err != nil {
		return ""
	}
	neutral, err := grammar.Parse(neutralText, def, max)
	if err != nil {
		return ""
	}
	noPrompt, err := grammar.Parse(noPromptText, def, max)
	if err != nil {
		return ""
	}
	if neutral.Duration != primary.Duration || noPrompt.Duration != primary.Duration {
		return ""
	}
	return primaryText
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
				// Wake primero: si «Ressy» suena en alguna parte del enunciado,
				// los gates de promedio no castigan el resto (p. ej. tarareo
				// antes de la orden en el mismo segmento).
				wakeStart := time.Now()
				wakeOff, wakeDist, wake := wakeOffset(samples)
				if !wake && len(samples) > 4*DefaultSampleRate {
					// Enunciado largo sin la palabra (TV/ambient continuo): una
					// orden hablada dura ~1-2,5 s; transcribir esto cada vez
					// compite con la captura justo al clipear.
					log.Printf("descartado: enunciado largo sin wake (%.1fs)", float64(len(samples))/float64(DefaultSampleRate))
					return
				}
				wakeScanMs := time.Since(wakeStart).Milliseconds()
				if wake {
					log.Printf("wake confirmado (offset %d ms, distancia %.1f, escaneo %d ms)", wakeOff*1000/DefaultSampleRate, wakeDist, wakeScanMs)
				}
				if !wake && isTonal(samples) {
					// Tarareo/canto sin palabras: ni se transcribe (con prompt,
					// whisper alucinaba «Ressy, clipea un minuto» sobre la melodía).
					log.Printf("descartado: tono sostenido (tarareo/música), no es voz")
					return
				}
				if !wake && !hasVoicedStructure(samples) {
					// Carraspera/tos/ruido aperiódico: sin frames con pitch no hay
					// voz que transcribir (el prompt inventaba la orden igual).
					log.Printf("descartado: sin estructura de voz (ruido/carraspera)")
					return
				}
				if !wake && !hasSyllableStructure(samples) {
					// Una sola ráfaga (carraspera con algo de voicing, golpe,
					// aplauso): una orden hablada tiene varios núcleos silábicos.
					log.Printf("descartado: sin estructura silábica (sonido impulsivo)")
					return
				}
				normalizeUtterance(samples) // nivel parejo lejos/cerca del micrófono, sin recortar
				text, err := tr.Transcribe(ctx, samples, DefaultSampleRate)
				if err != nil {
					log.Printf("transcripción: %v", err)
					return
				}
				// Rescate por wake: si hay «Ressy» pero la transcripción del
				// segmento completo no parsea (p. ej. tarareo previo que corta a
				// whisper), se re-transcribe desde el wake hasta +4 s.
				if wake {
					if _, perr := grammar.Parse(text, 30*time.Second, 5*time.Minute); perr != nil {
						end := wakeOff + 4*DefaultSampleRate
						if end > len(samples) {
							end = len(samples)
						}
						sub := append([]int16(nil), samples[wakeOff:end]...)
						normalizeUtterance(sub)
						if text2, err2 := tr.Transcribe(ctx, sub, DefaultSampleRate); err2 == nil {
							if _, perr2 := grammar.Parse(text2, 30*time.Second, 5*time.Minute); perr2 == nil {
								text = text2
							}
						}
					}
				}
				// Confirmación anti-alucinación. Si el primario parsea, se registra
				// la distancia de wake (útil para diagnosticar falsos positivos).
				// Sin wake de audio, la aceptación es estricta: distancia en zona
				// gris cercana (<26) y AMBOS verificadores sin sesgo deben parsear
				// con la misma duración que el primario.
				if cmd, perr := grammar.Parse(text, 30*time.Second, 5*time.Minute); perr == nil {
					log.Printf("candidato parseado (dist=%.1f, wake=%v, dur=%s): %q", wakeDist, wake, cmd.Duration, text)
					if !wake {
						if ct, ok := tr.(ConfirmTranscriber); ok {
							neutralText, nErr := ct.TranscribeNeutral(ctx, samples, DefaultSampleRate)
							if nErr != nil {
								log.Printf("confirmación neutral: %v", nErr)
								neutralText = ""
							}
							noPromptText, npErr := ct.TranscribeNoPrompt(ctx, samples, DefaultSampleRate)
							if npErr != nil {
								log.Printf("confirmación sin prompt: %v", npErr)
								noPromptText = ""
							}
							confirmed := confirmNoWake(text, neutralText, noPromptText, wakeDist, 30*time.Second, 5*time.Minute)
							if confirmed == "" {
								log.Printf("orden no confirmada (votación estricta sin wake, dist=%.1f): %q", wakeDist, text)
								return
							}
							text = confirmed
						}
					}
				}
				log.Printf("transcripción: %q", text)
				onUtterance(end, text)
			}(utt, end)
		}
	}
}
