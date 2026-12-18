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
	"syscall"
	"time"

	"github.com/loonbac/ressy-clips/internal/capture"
	"github.com/loonbac/ressy-clips/internal/clips"
	"github.com/loonbac/ressy-clips/internal/feedback"
	"github.com/loonbac/ressy-clips/internal/grammar"
	"github.com/loonbac/ressy-clips/internal/voice"
)

func defaultClipsDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "clips"
	}
	return filepath.Join(home, "Videos", "ressy-clips")
}

func main() {
	log.SetFlags(log.Ltime | log.Lmicroseconds)

	backend := flag.String("backend", "wf", "backend de captura: wf (wlr-screencopy) o kmsgrab (cero-copia, ffmpeg con CAP_SYS_ADMIN)")
	driDevice := flag.String("dri-device", "/dev/dri/card1", "dispositivo DRM para -backend kmsgrab")
	recorderBin := flag.String("recorder-bin", "wf-recorder", "grabador de pantalla (wlr-screencopy)")
	ffmpegBin := flag.String("ffmpeg-bin", "ffmpeg", "ffmpeg")
	ffprobeBin := flag.String("ffprobe-bin", "ffprobe", "ffprobe")
	niriBin := flag.String("niri-bin", "niri", "binario de niri para autodetectar la salida landscape")
	output := flag.String("output", "", "salida de pantalla a grabar (vacío = autodetectada landscape vía niri)")
	monitor := flag.String("monitor", "", "fuente pulse del monitor (vacío = autodetectada)")
	mic := flag.String("mic", "", "fuente pulse del micrófono (vacío = autodetectada)")
	clipsDir := flag.String("clips-dir", defaultClipsDir(), "carpeta de clips resultantes")
	segmentsDir := flag.String("segments-dir", filepath.Join(os.TempDir(), "ressy-clips", "segments"), "carpeta de segmentos en disco")
	retentionMin := flag.Int("retention-minutes", 5, "minutos de captura retenidos en disco")
	segmentSecs := flag.Int("segment-seconds", 5, "segundos por segmento")
	framerate := flag.Int("framerate", 60, "fps de captura")
	bitrateMbps := flag.Int("bitrate-mbps", 12, "bitrate de video NVENC en Mbps")
	maxClipSecs := flag.Int("max-clip-seconds", 300, "duración máxima de un clip hablado")
	defaultSecs := flag.Int("default-clip-seconds", 30, "duración si la orden no dice otra")
	whisperBin := flag.String("whisper-bin", "whisper-cli", "binario whisper.cpp")
	whisperModel := flag.String("whisper-model", "", "modelo GGML para whisper (vacío = voz desactivada)")
	noVoice := flag.Bool("no-voice", false, "no abrir el micrófono")
	noFeedback := flag.Bool("no-feedback", false, "sin notificación ni tono al detectar/guardar clips")
	noCapture := flag.Bool("no-capture", false, "no grabar pantalla (solo voz; para pruebas)")
	smokeClip := flag.Int("smoke-clip-seconds", 0, "si >0: extrae un clip de esa duración al cubrirla y sale (prueba de captura)")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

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
	if !*noCapture {
		mgr = capture.NewManager(capture.Config{
			Backend: *backend, DRMDevice: *driDevice,
			RecorderBin: *recorderBin, FFmpegBin: *ffmpegBin, FFProbeBin: *ffprobeBin,
			Output: *output, MonitorSource: *monitor, MicSource: *mic,
			Framerate: *framerate, BitrateBps: *bitrateMbps * 1_000_000,
			SegmentSeconds: *segmentSecs, Retention: time.Duration(*retentionMin) * time.Minute,
			SegmentsDir: *segmentsDir,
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
		if *noFeedback {
			return
		}
		go func() {
			actx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			if err := feedback.Announce(actx, *ffmpegBin, kind, title, body); err != nil {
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
		refs := make([]clips.SegmentRef, len(segs)) // ya cubierto o vencido el plazo: Extract juzga
		for i, s := range segs {
			refs[i] = clips.SegmentRef{Path: s.Path, Start: s.Start, Duration: s.Duration}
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

	if !*noVoice {
		tr, err := voice.NewWhisperTranscriber(*whisperBin, *whisperModel, "es", 15*time.Second)
		if err != nil {
			log.Printf("voz desactivada: %v", err)
		} else {
			frames, err := voice.AudioFrames(ctx, *ffmpegBin, *mic)
			if err != nil {
				log.Printf("micrófono no disponible, voz desactivada: %v", err)
			} else {
				log.Printf("escuchando órdenes («Ressy, clipea esto»…)")
				go voice.Run(ctx, frames, tr, func(end time.Time, transcript string) {
					cmd, err := grammar.Parse(transcript, time.Duration(*defaultSecs)*time.Second, time.Duration(*maxClipSecs)*time.Second)
					if err != nil {
						log.Printf("orden ignorada (%v): %q", err, transcript)
						return
					}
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

	<-ctx.Done()
	log.Println("cerrando…")
}
