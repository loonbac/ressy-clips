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

const (
	wakeConfirmMaxDist = 28.0
	nearMissMaxDist    = 26.0
	wakeFastPathMaxMs  = 1500
)

// collapseRepeatedSentences colapsa frases idénticas consecutivas: el ASR
// primario a veces repite el mismo comando («Ressy, clipea. Ressy, clipea.») y
// un segmento fusionado puede contener dos repeticiones legítimas. Conserva
// solo la primera de cada racha; las repeticiones no consecutivas (A B A) se
// mantienen intactas.
func collapseRepeatedSentences(text string) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return text
	}
	hadTrailing := strings.HasSuffix(trimmed, ".")
	parts := strings.Split(trimmed, ".")
	kept := make([]string, 0, len(parts))
	for _, p := range parts {
		s := strings.TrimSpace(p)
		if s == "" {
			continue
		}
		if len(kept) > 0 && kept[len(kept)-1] == s {
			continue
		}
		kept = append(kept, s)
	}
	if len(kept) == 0 {
		return text
	}
	out := strings.Join(kept, ". ")
	if hadTrailing {
		out += "."
	}
	return out
}

// strictCommand exige en el texto primario una orden explícita: un verbo de
// clip («clipea», «clipe» o «saca») como token, y el nombre «Ressy» (variante a
// distancia Damerau-Levenshtein <=2) en el mismo texto, salvo con «saca».
func strictCommand(text string) bool {
	tokens := grammar.NormalizeTokens(text)
	hasVerb := false
	verbIsSaca := false
	for _, t := range tokens {
		switch t {
		case "clipea", "clipe":
			hasVerb = true
		case "saca":
			hasVerb = true
			verbIsSaca = true
		}
	}
	if !hasVerb {
		return false
	}
	if verbIsSaca {
		return true
	}
	for _, t := range tokens {
		if grammar.IsStrictWakeToken(t) {
			return true
		}
	}
	return false
}

// confirmOrder acepta una orden con aceptación por capas: el primario debe
// parsear. Ruta rápida: distancia <28, wake dentro de los primeros 1500 ms y
// texto primario con orden estricta (verbo de clip + nombre o «saca»). Ruta de
// auditoría: distancia <26 y AMBOS verificadores parsean con la misma duración
// que el primario. Devuelve el texto confirmado o "" si no se confirma.
func confirmOrder(primaryText, neutralText, noPromptText string, wakeDist float64, wake bool, wakeOffsetMs int, def, max time.Duration) string {
	primary, err := grammar.Parse(primaryText, def, max)
	if err != nil {
		return ""
	}
	if wakeDist < wakeConfirmMaxDist && wakeOffsetMs <= wakeFastPathMaxMs && strictCommand(primaryText) {
		return primaryText
	}
	neutral, nErr := grammar.Parse(neutralText, def, max)
	noPrompt, npErr := grammar.Parse(noPromptText, def, max)
	if wakeDist < nearMissMaxDist && nErr == nil && npErr == nil &&
		neutral.Duration == primary.Duration && noPrompt.Duration == primary.Duration {
		return primaryText
	}
	return ""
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
				text = collapseRepeatedSentences(text)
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
							text2 = collapseRepeatedSentences(text2)
							if _, perr2 := grammar.Parse(text2, 30*time.Second, 5*time.Minute); perr2 == nil {
								text = text2
							}
						}
					}
				}
				// Confirmación anti-alucinación: la ruta rápida (dist<28,
				// offset<=1500 ms y orden estricta) acepta sin verificadores; si no,
				// se corren AMBAS pasadas sin sesgo y confirma solo la ruta de
				// auditoría (dist<26 y ambas con la misma duración que el primario).
				if cmd, perr := grammar.Parse(text, 30*time.Second, 5*time.Minute); perr == nil {
					log.Printf("candidato parseado (dist=%.1f, wake=%v, dur=%s): %q", wakeDist, wake, cmd.Duration, text)
					wakeOffMs := wakeOff * 1000 / DefaultSampleRate
					fastOK := wakeDist < wakeConfirmMaxDist && wakeOffMs <= wakeFastPathMaxMs && strictCommand(text)
					if !fastOK {
						neutralText, noPromptText := "", ""
						if ct, ok := tr.(ConfirmTranscriber); ok {
							var nErr error
							neutralText, nErr = ct.TranscribeNeutral(ctx, samples, DefaultSampleRate)
							if nErr != nil {
								log.Printf("confirmación neutral: %v", nErr)
								neutralText = ""
							}
							var npErr error
							noPromptText, npErr = ct.TranscribeNoPrompt(ctx, samples, DefaultSampleRate)
							if npErr != nil {
								log.Printf("confirmación sin prompt: %v", npErr)
								noPromptText = ""
							}
						}
						confirmed := confirmOrder(text, neutralText, noPromptText, wakeDist, wake, wakeOffMs, 30*time.Second, 5*time.Minute)
						if confirmed == "" {
							neutralCmd, nErr := grammar.Parse(neutralText, 30*time.Second, 5*time.Minute)
							noPromptCmd, npErr := grammar.Parse(noPromptText, 30*time.Second, 5*time.Minute)
							verifNeutral := nErr == nil
							verifNoPrompt := npErr == nil
							mismaDur := verifNeutral && verifNoPrompt && neutralCmd.Duration == cmd.Duration && noPromptCmd.Duration == cmd.Duration
							log.Printf("orden no confirmada (dist=%.1f wake=%v offset=%dms verif=%v/%v mismaDur=%v strict=%v): %q", wakeDist, wake, wakeOffMs, verifNeutral, verifNoPrompt, mismaDur, strictCommand(text), text)
							return
						}
						text = confirmed
					}
				}
				log.Printf("transcripción: %q", text)
				onUtterance(end, text)
			}(utt, end)
		}
	}
}
