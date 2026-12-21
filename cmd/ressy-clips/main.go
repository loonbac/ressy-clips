// ressy-clips: daemon sin UI que saca clips de la pantalla cuando se le dice
// «Ressy, clipea esto» (30 s por defecto o la duración hablada). Ver PRODUCT.md.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/loonbac/ressy-clips/internal/audio"
	"github.com/loonbac/ressy-clips/internal/capture"
	"github.com/loonbac/ressy-clips/internal/clips"
	"github.com/loonbac/ressy-clips/internal/config"
	"github.com/loonbac/ressy-clips/internal/feedback"
	"github.com/loonbac/ressy-clips/internal/grammar"
	"github.com/loonbac/ressy-clips/internal/voice"
)

// configPathFromArgs hace un pre-parseo mínimo de -config/--config (el paquete
// flag acepta ambas grafías) para cargar el archivo antes de definir el resto
// de flags con sus valores como defecto.
func configPathFromArgs(args []string) string {
	path := config.DefaultPath()
	for i, a := range args {
		if (a == "-config" || a == "--config") && i+1 < len(args) {
			return args[i+1]
		}
		for _, prefix := range []string{"-config=", "--config="} {
			if strings.HasPrefix(a, prefix) {
				return strings.TrimPrefix(a, prefix)
			}
		}
	}
	return path
}

func main() {
	log.SetFlags(log.Ltime | log.Lmicroseconds)
	// Sin argumentos (o con `tui`): entrar a la herramienta con su TUI, que
	// supervisa al daemon. `daemon` (o cualquier flag) corre en modo headless.
	if len(os.Args) == 1 || os.Args[1] == "tui" {
		os.Exit(runTUI())
	}
	if os.Args[1] == "daemon" {
		os.Args = append([]string{os.Args[0]}, os.Args[2:]...)
	}
	cfgPath := configPathFromArgs(os.Args[1:])
	cfg, cfgErr := config.Load(cfgPath)
	if cfgErr != nil {
		log.Fatalf("configuración: %v", cfgErr)
	}
	_ = flag.String("config", cfgPath, "archivo de configuración (la TUI lo escribe; los flags mandan)")
	recorderBin := flag.String("recorder-bin", cfg.RecorderBin, "grabador de pantalla (auto, gpu-screen-recorder o wf-recorder)")
	ffmpegBin := flag.String("ffmpeg-bin", cfg.FFmpegBin, "ffmpeg")
	ffprobeBin := flag.String("ffprobe-bin", cfg.FFProbeBin, "ffprobe")
	niriBin := flag.String("niri-bin", cfg.NiriBin, "binario de niri para autodetectar la salida landscape")
	output := flag.String("output", cfg.Output, "salida de pantalla a grabar (vacío = autodetectada landscape vía niri)")
	monitor := flag.String("monitor", cfg.MonitorSource, "fuente pulse del monitor (vacío = autodetectada)")
	mic := flag.String("mic", cfg.MicSource, "fuente pulse del micrófono (vacío = autodetectada)")
	clipsDir := flag.String("clips-dir", cfg.ClipsDir, "carpeta de clips resultantes")
	segmentsDir := flag.String("segments-dir", cfg.SegmentsDir, "carpeta de segmentos en disco")
	retentionMin := flag.Int("retention-minutes", cfg.RetentionMinutes, "minutos de captura retenidos en disco")
	segmentSecs := flag.Int("segment-seconds", cfg.SegmentSeconds, "segundos por segmento")
	framerate := flag.Int("framerate", cfg.Framerate, "fps de captura")
	bitrateMbps := flag.Int("bitrate-mbps", cfg.BitrateMbps, "bitrate de video NVENC en Mbps")
	maxClipSecs := flag.Int("max-clip-seconds", cfg.MaxClipSeconds, "duración máxima de un clip hablado")
	defaultSecs := flag.Int("default-clip-seconds", cfg.DefaultClipSeconds, "duración si la orden no dice otra")
	whisperBin := flag.String("whisper-bin", cfg.WhisperBin, "binario whisper.cpp")
	whisperModel := flag.String("whisper-model", cfg.WhisperModel, "modelo GGML para whisper (vacío = ruta por defecto, se descarga si falta)")
	noVoice := flag.Bool("no-voice", cfg.NoVoice, "no abrir el micrófono")
	noFeedback := flag.Bool("no-feedback", cfg.NoFeedback, "sin notificación ni tono al detectar/guardar clips")
	soundVolume := flag.Int("sound-volume", cfg.SoundVolume, "volumen del sonido de clip (0-100)")
	noCapture := flag.Bool("no-capture", false, "no grabar pantalla (solo voz; para pruebas)")
	smokeClip := flag.Int("smoke-clip-seconds", 0, "si >0: extrae un clip de esa duración al cubrirla y sale (prueba de captura)")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Valores en vivo: el archivo de configuración puede cambiar en caliente
	// (la TUI guarda al ajustar el volumen) y el daemon los aplica sin reiniciar.
	live := &liveValues{}
	live.volume.Store(int32(*soundVolume))
	live.noFeedback.Store(*noFeedback)
	live.defaultSecs.Store(int32(*defaultSecs))
	live.maxSecs.Store(int32(*maxClipSecs))
	var initMod time.Time
	var initSize int64
	if info, err := os.Stat(cfgPath); err == nil {
		initMod, initSize = info.ModTime(), info.Size()
	}
	go watchConfig(ctx, cfgPath, live, initMod, initSize)

	// Fuentes pulse: autodetección solo si hacen falta (captura o voz).
	if (*monitor == "" || *mic == "") && (!*noCapture || !*noVoice) {
		autoMic, autoMon, err := capture.DetectPulseSources(ctx, *ffmpegBin)
		if err != nil {
			log.Fatalf("fuentes pulse: %v (pasa -mic/-monitor a mano)", err)
		}
		if *mic == "" {
			*mic = autoMic
		}
		if *monitor == "" {
			*monitor = autoMon
		}
		log.Printf("fuentes pulse: mic=%s monitor=%s", *mic, *monitor)
	}

	var mgr *capture.Manager
	if !*noCapture && *output == "" {
		if detected, err := capture.DetectLandscapeOutput(ctx, *niriBin); err == nil {
			*output = detected
			log.Printf("salida autodetectada (landscape): %s", *output)
		} else {
			log.Printf("sin salida landscape vía niri (%v); el grabador usará su defecto", err)
		}
	}
	var audioRouter *audio.Router
	if !*noCapture {
		// Separación en 3 pistas: buses PipeWire para escritorio (sin Discord) y
		// Discord (fan-out de cada stream a su bus, sin tocar la salida física).
		// Si el router falla se sigue con la pista única monitor+micro.
		audioRouter = audio.NewRouter()
		tracks := []capture.AudioTrackConfig{
			{Name: "escritorio", Source: audio.MonitorEscritorio},
			{Name: "micro", Source: *mic},
			{Name: "discord", Source: audio.MonitorDiscord},
		}
		if err := audioRouter.Start(ctx); err != nil {
			log.Printf("separación de audio no disponible (%v); se captura una pista mezclada", err)
			audioRouter = nil
			tracks = nil
		}
		if audioRouter != nil {
			defer audioRouter.Stop()
		}
		mgr = capture.NewManager(capture.Config{
			RecorderBin: capture.ResolveRecorderBin(*recorderBin), FFmpegBin: *ffmpegBin, FFProbeBin: *ffprobeBin,
			Output: *output, MonitorSource: *monitor, MicSource: *mic,
			Framerate: *framerate, BitrateBps: *bitrateMbps * 1_000_000,
			SegmentSeconds: *segmentSecs, Retention: time.Duration(*retentionMin) * time.Minute,
			SegmentsDir: *segmentsDir, AudioTracks: tracks,
		})
		if err := mgr.Start(ctx); err != nil {
			log.Fatalf("captura: %v", err)
		}
		defer mgr.Stop()
		go mgr.RunMaintainer(ctx)
	}

	// segmentoCubierto dice si la línea de tiempo ya contiene [end-dur, end].
	segmentoCubierto := func(segs []capture.Segment, end time.Time, dur time.Duration) bool {
		return len(segs) > 0 && !segs[0].Start.After(end.Add(-dur)) && !segs[len(segs)-1].End().Before(end.Add(-250*time.Millisecond))
	}
	announce := func(kind feedback.Kind, title, body string) {
		if live.noFeedback.Load() {
			return
		}
		go func() {
			actx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			if err := feedback.Announce(actx, *ffmpegBin, kind, title, body, int(live.volume.Load())); err != nil {
				log.Printf("feedback (%s): %v", title, err)
			}
		}()
	}
	extractAt := func(end time.Time, dur time.Duration) (string, error) {
		if mgr == nil {
			return "", fmt.Errorf("captura desactivada")
		}
		// El segmento que contiene el fin del enunciado puede seguir abierto:
		// se espera a que cierre (como mucho un segmento) antes de extraer;
		// si no cubre, Extract devuelve su error nombrado en vez de un clip corto.
		var segs []capture.Segment
		deadline := time.Now().Add(12 * time.Second)
		for {
			var err error
			segs, err = mgr.Segments(ctx)
			if err != nil {
				return "", err
			}
			if segmentoCubierto(segs, end, dur) || time.Now().After(deadline) {
				break
			}
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(250 * time.Millisecond):
			}
		}
		// Pista Discord solo si hubo un stream de Discord activo en la ventana:
		// «si no hay discord abierto entonces se ignora la pista».
		includeDiscord := audioRouter != nil && audioRouter.DiscordActiveBetween(end.Add(-dur), end)
		refs := make([]clips.SegmentRef, len(segs)) // ya cubierto o vencido el plazo: Extract juzga
		for i, s := range segs {
			ref := clips.SegmentRef{
				Path: s.Path, AudioExpected: s.AudioExpected,
				Start: s.Start, Duration: s.Duration,
			}
			// Modo de respaldo (router caído): una sola pista con nombre "" es el
			// formato legacy de pista mezclada; se pasa tal cual al extractor.
			if len(s.Tracks) == 1 && s.Tracks[0].Name == "" {
				ref.AudioPaths = s.Tracks[0].Paths
				ref.AudioStart = s.Tracks[0].Start
				ref.AudioCovered = s.Tracks[0].Covered
				ref.AudioExpected = true
			} else if len(s.Tracks) > 0 {
				ref.AudioExpected = true
				ref.Tracks = make([]clips.TrackRef, 0, len(s.Tracks))
				for _, name := range []string{"escritorio", "micro", "discord"} {
					if name == "discord" && !includeDiscord {
						continue
					}
					for _, tr := range s.Tracks {
						if tr.Name != name {
							continue
						}
						ref.Tracks = append(ref.Tracks, clips.TrackRef{
							Name: tr.Name, Title: clips.DefaultTrackTitle(tr.Name),
							Paths: tr.Paths, Start: tr.Start, Covered: tr.Covered,
						})
					}
				}
			}
			refs[i] = ref
		}
		name := end.Format("2006-01-02_15-04-05") + ".mp4"
		out := filepath.Join(*clipsDir, name)
		if _, err := os.Stat(out); err == nil {
			out = filepath.Join(*clipsDir, fmt.Sprintf("%s-%d.mp4", end.Format("2006-01-02_15-04-05"), end.UnixNano()%100000))
		}
		if err := clips.Extract(ctx, *ffmpegBin, refs, end, dur, out); err != nil {
			return "", err
		}
		log.Printf("clip guardado: %s (%s)", out, dur)
		return out, nil
	}

	if *smokeClip > 0 {
		if mgr == nil {
			log.Fatal("-smoke-clip-seconds necesita captura activa")
		}
		deadline := time.Now().Add(90 * time.Second)
		for time.Now().Before(deadline) {
			segs, _ := mgr.Segments(ctx)
			if len(segs) > 0 {
				end := segs[len(segs)-1].End()
				if !segs[0].Start.After(end.Add(-time.Duration(*smokeClip) * time.Second)) {
					if _, err := extractAt(end, time.Duration(*smokeClip)*time.Second); err != nil {
						log.Fatalf("smoke clip: %v", err)
					}
					return
				}
			}
			time.Sleep(time.Second)
		}
		log.Fatal("smoke clip: los segmentos no cubrieron la duración en 90 s")
	}

	if !*noVoice && *whisperModel == "" {
		*whisperModel = voice.DefaultModelPath()
		if err := voice.EnsureModel(ctx, *whisperModel); err != nil {
			log.Printf("modelo whisper no disponible (%v); voz desactivada", err)
			*noVoice = true
		}
	}
	if !*noVoice {
		// El modelo small de confirmación baja en segundo plano la primera vez;
		// mientras tanto las confirmaciones usan el modelo principal.
		go func() {
			if err := voice.EnsureSmallModel(ctx); err != nil {
				log.Printf("modelo small de confirmación no disponible (%v): se confirma con el principal", err)
			}
		}()
		// El modelo Silero VAD de whisper-cli baja también en segundo plano;
		// mientras tanto whisper-cli corre sin flags VAD.
		go func() {
			if err := voice.EnsureVADModel(ctx); err != nil {
				log.Printf("modelo VAD no disponible (%v): se transcribe sin VAD", err)
			}
		}()
	}
	var voiceTr *voice.WhisperTranscriber
	if !*noVoice {
		tr, err := voice.NewWhisperTranscriber(*whisperBin, *whisperModel, cfg.WhisperLang, 15*time.Second)
		if err != nil {
			log.Printf("voz desactivada: %v", err)
		} else {
			voiceTr = tr
			defer voiceTr.Close()
			frames, err := voice.AudioFrames(ctx, *ffmpegBin, *mic)
			if err != nil {
				log.Printf("micrófono no disponible, voz desactivada: %v", err)
			} else {
				log.Printf("escuchando órdenes («Ressy, clipea esto»…)")
				var dedupe orderDedupe
				go voice.Run(ctx, frames, tr, func(end time.Time, transcript string) {
					cmd, err := grammar.Parse(transcript, time.Duration(live.defaultSecs.Load())*time.Second, time.Duration(live.maxSecs.Load())*time.Second)
					if err != nil {
						log.Printf("orden ignorada (%v): %q", err, transcript)
						return
					}
					if !dedupe.allowFor(end, cmd.Duration) {
						log.Printf("orden repetida ignorada (misma duración %s dentro de %s): %q", cmd.Duration, dedupeWindow, transcript)
						return
					}
					dedupe.mark(end, cmd.Duration)
					announce(feedback.Detection, "Clip en camino", fmt.Sprintf("Orden detectada: extrayendo %s…", cmd.Duration))
					go func() {
						out, err := extractAt(end, cmd.Duration)
						if err != nil {
							log.Printf("clip falló: %v", err)
							announce(feedback.Error, "No se pudo guardar el clip", fmt.Sprintf("Clip de %s: %v", cmd.Duration, err))
							return
						}
						announce(feedback.Success, "Clip guardado", fmt.Sprintf("Clip de %s: %s", cmd.Duration, filepath.Base(out)))
					}()
				})
			}
		}
	}

	// Si la captura queda irrecuperable tras agotar los reinicios, salir con
	// error para que systemd relance el servicio (Restart=on-failure). Sin esto
	// el daemon seguiría vivo con la captura muerta y ningún clip podría salir.
	if mgr != nil {
		select {
		case <-ctx.Done():
		case <-mgr.Fatal():
			log.Println("captura irrecuperable: saliendo para que systemd reinicie el servicio")
			stop() // cancela el contexto: la voz y el resto de goroutines terminan ordenadamente
		}
	}
	<-ctx.Done()
	if mgr != nil {
		select {
		case <-mgr.Fatal():
			mgr.Stop() // os.Exit no ejecuta defers: parar procesos a mano antes de salir
			if voiceTr != nil {
				_ = voiceTr.Close()
			}
			if audioRouter != nil {
				audioRouter.Stop()
			}
			os.Exit(1)
		default:
		}
	}
	log.Println("cerrando…")
}

// liveValues son los ajustes que pueden cambiar en caliente recargando el
// archivo de configuración (volumen, avisos y duraciones de clip).
type liveValues struct {
	volume      atomic.Int32
	noFeedback  atomic.Bool
	defaultSecs atomic.Int32
	maxSecs     atomic.Int32
}

// watchConfig vigila el archivo de configuración y aplica los cambios en vivo
// sin reiniciar captura ni voz. Un archivo inválido se loguea y se conserva
// el valor anterior.
// lastMod/lastSize los captura el llamante de forma síncrona antes de lanzar
// la goroutine: si no, un cambio de archivo en esa ventana se perdería.
func watchConfig(ctx context.Context, path string, live *liveValues, lastMod time.Time, lastSize int64) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			info, err := os.Stat(path)
			if err != nil {
				continue
			}
			if info.ModTime().Equal(lastMod) && info.Size() == lastSize {
				continue
			}
			lastMod, lastSize = info.ModTime(), info.Size()
			loaded, err := config.Load(path)
			if err != nil {
				log.Printf("recargar configuración: %v", err)
				continue
			}
			if err := loaded.Validate(); err != nil {
				log.Printf("recargar configuración: %v (se mantiene la anterior)", err)
				continue
			}
			live.volume.Store(int32(loaded.SoundVolume))
			live.noFeedback.Store(loaded.NoFeedback)
			live.defaultSecs.Store(int32(loaded.DefaultClipSeconds))
			live.maxSecs.Store(int32(loaded.MaxClipSeconds))
			log.Printf("configuración recargada: volumen %d%%, avisos=%v, clip por defecto %ds", loaded.SoundVolume, !loaded.NoFeedback, loaded.DefaultClipSeconds)
		}
	}
}
