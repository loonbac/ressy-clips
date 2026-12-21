package voice

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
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
	wakeFastPathMaxMs  = 1500
	// fastPlateauMax y fastWidth28Min exigen que el valle de distancia del
	// wake sea sostenido (no un dip estrecho). Medido sobre grabaciones
	// reales del dueño (limpias y con ruido SNR 10/5 dB): width28 3-6,
	// plateauMean 19.8-28.4. Negativos reales (hum, carraspera, ambiente):
	// width28==0 y plateauMean 31.5-37.2 (margen >=2.0). Los proxies
	// pitch-shift +/-20% se solapan parcialmente (limitación declarada:
	// proxy débil, no otro hablante real). Se eligen W=2, P=29.5 para
	// margen sobre negativos reales sin rechazar positivos limpios/noisy.
	fastPlateauMax  = 29.5
	fastWidth28Min  = 2
	fastMaxTokens   = 8
	fastMaxNonCmdTk = 1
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

func isCommandToken(t string) bool {
	if grammar.IsStrictWakeToken(t) {
		return true
	}
	switch t {
	case "clipea", "clipe", "saca", "clip", "un", "una", "esto", "eso",
		"segundos", "segundo", "minuto", "minutos":
		return true
	}
	// Números en palabras (rango de la gramática) y dígitos.
	numberWords := map[string]bool{
		"uno": true, "dos": true, "tres": true, "cuatro": true, "cinco": true,
		"seis": true, "siete": true, "ocho": true, "nueve": true, "diez": true,
		"once": true, "doce": true, "trece": true, "catorce": true, "quince": true,
		"dieciseis": true, "diecisiete": true, "dieciocho": true, "diecinueve": true,
		"veinte": true, "treinta": true, "cuarenta": true, "cincuenta": true, "sesenta": true,
	}
	if numberWords[t] {
		return true
	}
	if t == "" {
		return false
	}
	n := 0
	for i := 0; i < len(t); i++ {
		if t[i] < '0' || t[i] > '9' {
			return false
		}
		n = n*10 + int(t[i]-'0')
	}
	return n >= 1 && n <= 300
}

// textPurityOK rechaza textos donde la transcripción arrastra palabras ajenas
// a una orden de clip (p. ej. habla de TV absorbida por el prompt sesgado).
// El FP medido ("Ressy, clipea un minuto de lovi") tiene 2 tokens no-comando
// ({de,lovi}) y queda fuera con límite <=1. Tradeoff: una orden real seguida
// de habla extra en el mismo enunciado ("... por favor" = 2 tokens) también se
// rechazaría; <=1 se elige porque el FP real tiene 2 y los comandos reales
// observados son cortos. El conteo es sobre tokens normalizados.
func textPurityOK(text string) bool {
	tokens := grammar.NormalizeTokens(text)
	if len(tokens) == 0 || len(tokens) > fastMaxTokens {
		return false
	}
	nonCmd := 0
	for _, t := range tokens {
		if !isCommandToken(t) {
			nonCmd++
			if nonCmd > fastMaxNonCmdTk {
				return false
			}
		}
	}
	return true
}

// strictCommand exige en el texto primario una orden explícita: un verbo de
// clip («clipea», «clipe» o «saca») como token, y el nombre «Ressy» (variante a
// distancia Damerau-Levenshtein <=2) en el mismo texto, salvo con «saca».
// Además exige pureza de texto (sin palabras ajenas arrastradas por el ASR).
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
	if !textPurityOK(text) {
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

// fastAccept decide la vía rápida de aceptación: valle acústico sostenido,
// texto primario con orden estricta y verbo de clip en al menos una pasada
// sin sesgo (neutra o sin prompt).
func fastAccept(primary, neutral, noPrompt string, dist float64, wakeOffsetMs int, plateauMean float64, width28 int) bool {
	return dist < wakeConfirmMaxDist && wakeOffsetMs <= wakeFastPathMaxMs &&
		plateauMean <= fastPlateauMax && width28 >= fastWidth28Min &&
		strictCommand(primary) &&
		(hasClipVerbInUnbiasedText(neutral) || hasClipVerbInUnbiasedText(noPrompt))
}

// confirmOrder acepta una orden con aceptación por capas: el primario debe
// parsear. Ruta rápida: distancia <28, wake dentro de los primeros 1500 ms,
// valle acústico sostenido (plateauMean/width28), texto primario con orden
// estricta (verbo de clip + nombre o «saca», y texto puro) y verbo de clip en
// al menos una pasada sin sesgo (neutra o sin prompt). Ruta de auditoría:
// AMBOS verificadores parsean con la misma duración que el primario, sin
// veto duro de DTW (una orden real confirmada sin sesgo se acepta aunque el
// wake falle o la distancia sea alta; la confirmación sin sesgo es la que
// filtra alucinaciones). Devuelve el texto confirmado o "" si no se confirma.
func confirmOrder(primaryText, neutralText, noPromptText string, wakeDist float64, wake bool, wakeOffsetMs int, plateauMean float64, width28 int, def, max time.Duration) string {
	primary, err := grammar.Parse(primaryText, def, max)
	if err != nil {
		return ""
	}
	if fastAccept(primaryText, neutralText, noPromptText, wakeDist, wakeOffsetMs, plateauMean, width28) {
		return primaryText
	}
	neutral, nErr := grammar.Parse(neutralText, def, max)
	noPrompt, npErr := grammar.Parse(noPromptText, def, max)
	if nErr == nil && npErr == nil &&
		neutral.Duration == primary.Duration && noPrompt.Duration == primary.Duration {
		return primaryText
	}
	return ""
}

// clipVerbSkeletons son los esqueletos fonéticos aproximados que cuentan como
// verbo de clip en una pasada sin sesgo. Se aceptan como subcadena del token
// transformado: el ASR fusiona el nombre con el verbo («Recyclipea») o deforma
// el ataque («lipea», «SACONCLIP»).
var clipVerbSkeletons = []string{
	"klipea", "klipe", "klipa", "klip",
	"lipea", "lipe", "lipa", "saka",
}

// phoneticClipSkeleton transforma un token normalizado (minúsculas, sin
// tildes) a un esqueleto fonético aproximado del español: qu->k, ch->x,
// ll->y, c(e/i)->s, c->k, z->s, g(e/i)->j, v->b y colapsa letras repetidas.
func phoneticClipSkeleton(token string) string {
	var b strings.Builder
	for i := 0; i < len(token); i++ {
		c := token[i]
		switch {
		case c == 'q' && i+1 < len(token) && token[i+1] == 'u':
			b.WriteByte('k')
			i++
		case c == 'c' && i+1 < len(token) && token[i+1] == 'h':
			b.WriteByte('x')
			i++
		case c == 'l' && i+1 < len(token) && token[i+1] == 'l':
			b.WriteByte('y')
			i++
		case c == 'c':
			if i+1 < len(token) && (token[i+1] == 'e' || token[i+1] == 'i') {
				b.WriteByte('s')
			} else {
				b.WriteByte('k')
			}
		case c == 'z':
			b.WriteByte('s')
		case c == 'g':
			if i+1 < len(token) && (token[i+1] == 'e' || token[i+1] == 'i') {
				b.WriteByte('j')
			} else {
				b.WriteByte('g')
			}
		case c == 'v':
			b.WriteByte('b')
		default:
			b.WriteByte(c)
		}
	}
	raw := b.String()
	var out strings.Builder
	for i := 0; i < len(raw); i++ {
		if i > 0 && raw[i] == raw[i-1] {
			continue
		}
		out.WriteByte(raw[i])
	}
	return out.String()
}

// hasClipVerbInUnbiasedText dice si el texto de una pasada sin sesgo (neutra o
// sin prompt) conserva un verbo de clip reconocible. Los tokens se normalizan
// como en la gramática y se comparan por esqueleto fonético contra
// clipVerbSkeletons; el positivo real medido conserva «Recyclipea esto.» en la
// pasada neutra, y los dos FP medidos no producen ningún esqueleto de verbo.
func hasClipVerbInUnbiasedText(text string) bool {
	for _, token := range grammar.NormalizeTokens(text) {
		sk := phoneticClipSkeleton(token)
		for _, verb := range clipVerbSkeletons {
			if strings.Contains(sk, verb) {
				return true
			}
		}
	}
	return false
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

// candidateDumpMaxFiles es el cupo de WAVs retenidos en el directorio de
// volcados; los más viejos por mtime se borran tras escribir uno nuevo.
const candidateDumpMaxFiles = 100

// candidateDumpEnabled indica si el volcado opt-in de enunciados candidatos
// está activo (env RESSY_DUMP_CANDIDATES no vacío).
func candidateDumpEnabled() bool {
	return strings.TrimSpace(os.Getenv("RESSY_DUMP_CANDIDATES")) != ""
}

// acceptedDumpEnabled indica si el volcado opt-in de enunciados aceptados
// (que disparan un clip) está activo (env RESSY_DUMP_ACCEPTED no vacío).
func acceptedDumpEnabled() bool {
	return strings.TrimSpace(os.Getenv("RESSY_DUMP_ACCEPTED")) != ""
}

// candidateDumpDir resuelve el directorio de volcados: caché de usuario, con
// fallback a temporales si os.UserCacheDir no está disponible.
func candidateDumpDir() string {
	if cache, err := os.UserCacheDir(); err == nil && cache != "" {
		return filepath.Join(cache, "ressy-clips", "candidates")
	}
	return filepath.Join(os.TempDir(), "ressy-clips-candidates")
}

// candidateDumpFilename arma el nombre del WAV: solo timestamp, resultado y
// números (distancia/offset), sin texto transcrito.
func candidateDumpFilename(ts time.Time, outcome string, dist float64, offsetMs int) string {
	switch outcome {
	case "accept", "reject", "filter_tonal", "filter_unvoiced", "filter_impulsive":
	default:
		outcome = "reject"
	}
	return ts.Format("20060102-150405.000") + "_" + outcome +
		"_d" + strconv.FormatFloat(dist, 'f', 1, 64) +
		"_o" + strconv.Itoa(offsetMs) + "ms.wav"
}

type candidateDumpFile struct {
	name    string
	modTime time.Time
}

// planCandidateDumpRotation decide qué archivos borrar para conservar como
// máximo max WAVs, del más viejo al más nuevo por mtime.
func planCandidateDumpRotation(files []candidateDumpFile, max int) []string {
	if max < 0 {
		max = 0
	}
	if len(files) <= max {
		return nil
	}
	sorted := append([]candidateDumpFile(nil), files...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].modTime.Equal(sorted[j].modTime) {
			return sorted[i].name < sorted[j].name
		}
		return sorted[i].modTime.Before(sorted[j].modTime)
	})
	n := len(sorted) - max
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, sorted[i].name)
	}
	return out
}

// rotateCandidateDumps borra los WAV más viejos del directorio hasta dejar
// como máximo max archivos.
func rotateCandidateDumps(dir string, max int) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	files := make([]candidateDumpFile, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".wav") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, candidateDumpFile{name: e.Name(), modTime: info.ModTime()})
	}
	var firstErr error
	for _, name := range planCandidateDumpRotation(files, max) {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// dumpCandidateAudio escribe el enunciado como WAV 16 kHz mono s16 y aplica la
// rotación del directorio. Reutiliza writeWAV de whisper.go.
func dumpCandidateAudio(dir string, samples []int16, sampleRate int, filename string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, filename), writeWAV(samples, sampleRate), 0o644); err != nil {
		return err
	}
	return rotateCandidateDumps(dir, candidateDumpMaxFiles)
}

// Run segmenta los frames, transcribe cada enunciado terminado y avisa con el
// instante de fin del enunciado (no el de fin de la transcripción): la ventana
// del clip debe cerrar cuando el usuario deja de hablar.
func Run(ctx context.Context, frames <-chan []int16, tr Transcriber, onUtterance func(end time.Time, transcript string)) {
	runWithWake(ctx, frames, tr, wakeOffset, onUtterance)
}

// runWithWake es el cuerpo de Run con la detección de wake inyectable para
// pruebas (evita variables globales mutables).
func runWithWake(ctx context.Context, frames <-chan []int16, tr Transcriber, wakeFn func([]int16) (int, float64, bool, float64, int), onUtterance func(end time.Time, transcript string)) {
	// Gates de volcado leídos una sola vez por Run (opt-in explícito: nunca
	// se persiste audio del micrófono sin RESSY_DUMP_CANDIDATES o RESSY_DUMP_ACCEPTED).
	dumpEnabled := candidateDumpEnabled()
	dumpAccepted := dumpEnabled || acceptedDumpEnabled()
	dumpDir := ""
	if dumpAccepted {
		dumpDir = candidateDumpDir()
	}
	var dumpErrOnce sync.Once
	logDumpErr := func(err error) {
		dumpErrOnce.Do(func() { log.Printf("dump de candidatos: %v", err) })
	}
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
				wakeOff, wakeDist, wake, plateauMean, width28 := wakeFn(samples)
				wakeOffMs := wakeOff * 1000 / DefaultSampleRate
				if !wake && len(samples) > 4*DefaultSampleRate {
					// Enunciado largo sin la palabra (TV/ambient continuo): una
					// orden hablada dura ~1-2,5 s; transcribir esto cada vez
					// compite con la captura justo al clipear.
					log.Printf("descartado: enunciado largo sin wake (%.1fs, dist=%.1f plateau=%.1f width28=%d)", float64(len(samples))/float64(DefaultSampleRate), wakeDist, plateauMean, width28)
					return
				}
				wakeScanMs := time.Since(wakeStart).Milliseconds()
				if wake {
					log.Printf("wake confirmado (offset %d ms, distancia %.1f, plateau=%.1f, width28=%d, escaneo %d ms)", wakeOffMs, wakeDist, plateauMean, width28, wakeScanMs)
				}
				dumpFilteredWake := func(label string) {
					if dumpEnabled && wake {
						name := candidateDumpFilename(time.Now(), label, wakeDist, wakeOffMs)
						if err := dumpCandidateAudio(dumpDir, samples, DefaultSampleRate, name); err != nil {
							logDumpErr(err)
						}
					}
				}
				if isTonal(samples) {
					// Tarareo/canto sin palabras: ni se transcribe (con prompt,
					// whisper alucinaba «Ressy, clipea un minuto» sobre la melodía).
					// Se aplica siempre, incluso con wake=true: un falso positivo
					// del DTW no debe saltarse los filtros acústicos.
					dumpFilteredWake("filter_tonal")
					log.Printf("descartado: tono sostenido (tarareo/música), no es voz")
					return
				}
				if !hasVoicedStructure(samples) {
					// Carraspera/tos/ruido aperiódico: sin frames con pitch no hay
					// voz que transcribir (el prompt inventaba la orden igual).
					dumpFilteredWake("filter_unvoiced")
					log.Printf("descartado: sin estructura de voz (ruido/carraspera)")
					return
				}
				if !hasSyllableStructure(samples) {
					// Una sola ráfaga (carraspera con algo de voicing, golpe,
					// aplauso): una orden hablada tiene varios núcleos silábicos.
					dumpFilteredWake("filter_impulsive")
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
				// offset<=1500 ms, valle sostenido y orden estricta) exige además
				// verbo de clip en la pasada neutra o sin prompt; si no, se corre
				// la ruta de auditoría con AMBAS pasadas sin sesgo (dist<26 y
				// ambas con la misma duración que el primario).
				if cmd, perr := grammar.Parse(text, 30*time.Second, 5*time.Minute); perr == nil {
					log.Printf("candidato parseado (dist=%.1f wake=%v offset=%dms plateau=%.1f width28=%d dur=%s): %q", wakeDist, wake, wakeOffMs, plateauMean, width28, cmd.Duration, text)
					outcome := "accept"
					fastOK := wakeDist < wakeConfirmMaxDist && wakeOffMs <= wakeFastPathMaxMs &&
						plateauMean <= fastPlateauMax && width28 >= fastWidth28Min &&
						strictCommand(text)
					// Las pasadas sin sesgo que deciden el gate transcriben el
					// enunciado COMPLETO. Recortar desde wakeOffset parte la frase
					// cuando el offset es un falso mínimo del DTW (medido: órdenes
					// reales como «Resy, clipea esto.» llegaban a whisper como
					// «¡Esto!»/«¡Suscríbete!» sobre el recorte). En vía rápida se
					// transcriben una sola vez de forma síncrona para decidir el
					// gate de texto sin sesgo (sin repetir en un bloque posterior).
					verifSamples := samples
					if !fastOK {
						neutralText, noPromptText := "", ""
						if ct, ok := tr.(ConfirmTranscriber); ok {
							var nErr error
							neutralText, nErr = ct.TranscribeNeutral(ctx, verifSamples, DefaultSampleRate)
							if nErr != nil {
								log.Printf("confirmación neutral: %v", nErr)
								neutralText = ""
							}
							// Cortocircuito: confirmOrder exige que AMBAS pasadas
							// (neutral y sin prompt) coincidan con la duración de cmd.
							// Si la neutral ya falló o difiere, ahorrar la segunda pasada.
							if neutralCmd, pErr := grammar.Parse(neutralText, 30*time.Second, 5*time.Minute); pErr == nil && neutralCmd.Duration == cmd.Duration {
								var npErr error
								noPromptText, npErr = ct.TranscribeNoPrompt(ctx, verifSamples, DefaultSampleRate)
								if npErr != nil {
									log.Printf("confirmación sin prompt: %v", npErr)
									noPromptText = ""
								}
							}
						}
						confirmed := confirmOrder(text, neutralText, noPromptText, wakeDist, wake, wakeOffMs, plateauMean, width28, 30*time.Second, 5*time.Minute)
						if confirmed == "" {
							neutralCmd, nErr := grammar.Parse(neutralText, 30*time.Second, 5*time.Minute)
							noPromptCmd, npErr := grammar.Parse(noPromptText, 30*time.Second, 5*time.Minute)
							verifNeutral := nErr == nil
							verifNoPrompt := npErr == nil
							mismaDur := verifNeutral && verifNoPrompt && neutralCmd.Duration == cmd.Duration && noPromptCmd.Duration == cmd.Duration
							log.Printf("orden no confirmada (dist=%.1f wake=%v offset=%dms plateau=%.1f width28=%d verif=%v/%v mismaDur=%v strict=%v): %q", wakeDist, wake, wakeOffMs, plateauMean, width28, verifNeutral, verifNoPrompt, mismaDur, strictCommand(text), text)
							outcome = "reject"
						} else {
							text = confirmed
						}
					} else {
						// Vía rápida: la pasada neutra basta si ya trae el verbo de
						// clip. Solo cuando no lo trae se corre la segunda pasada
						// (sin prompt, mismo modelo small ~5,6 s): así una orden real
						// se acepta en un solo ASR de confirmación (~5,6 s) y el
						// rechazo no paga dos pasadas cuando la neutra ya descarta.
						neutralText, noPromptText := "", ""
						if ct, ok := tr.(ConfirmTranscriber); ok {
							var nErr error
							neutralText, nErr = ct.TranscribeNeutral(ctx, verifSamples, DefaultSampleRate)
							if nErr != nil {
								log.Printf("verificación trim neutral: %v", nErr)
								neutralText = ""
							}
							if !hasClipVerbInUnbiasedText(neutralText) {
								var npErr error
								noPromptText, npErr = ct.TranscribeNoPrompt(ctx, verifSamples, DefaultSampleRate)
								if npErr != nil {
									log.Printf("verificación trim sin prompt: %v", npErr)
									noPromptText = ""
								}
							}
						}
						if fastAccept(text, neutralText, noPromptText, wakeDist, wakeOffMs, plateauMean, width28) {
							log.Printf("verificación trim (vía rápida confirmada): neutral=%q noprompt=%q", neutralText, noPromptText)
						} else {
							neutralCmd, nErr := grammar.Parse(neutralText, 30*time.Second, 5*time.Minute)
							noPromptCmd, npErr := grammar.Parse(noPromptText, 30*time.Second, 5*time.Minute)
							verifNeutral := nErr == nil
							verifNoPrompt := npErr == nil
							mismaDur := verifNeutral && verifNoPrompt && neutralCmd.Duration == cmd.Duration && noPromptCmd.Duration == cmd.Duration
							log.Printf("orden no confirmada (dist=%.1f wake=%v offset=%dms plateau=%.1f width28=%d verif=%v/%v mismaDur=%v strict=%v; verificación trim neutral=%q noprompt=%q): %q", wakeDist, wake, wakeOffMs, plateauMean, width28, verifNeutral, verifNoPrompt, mismaDur, strictCommand(text), neutralText, noPromptText, text)
							outcome = "reject"
						}
					}
					if (outcome == "accept" && dumpAccepted) || dumpEnabled {
						name := candidateDumpFilename(time.Now(), outcome, wakeDist, wakeOffMs)
						if err := dumpCandidateAudio(dumpDir, samples, DefaultSampleRate, name); err != nil {
							logDumpErr(err)
						}
					}
					if outcome == "reject" {
						return
					}
				}
				log.Printf("transcripción: %q", text)
				onUtterance(end, text)
			}(utt, end)
		}
	}
}
