// Package voice escucha el micrófono, recorta enunciados por actividad y los
// transcribe solo cuando hay habla: el silencio no cuesta inferencia.
package voice

import "math"

// Segmenter agrupa frames de 20 ms en enunciados delimitados por silencio.
type Segmenter struct {
	hangoverFrames int
	maxFrames      int
	minSamples     int
	preFrames      int // frames previos al disparo que se anteponen al enunciado

	noiseFloor float64
	inSpeech   bool
	silence    int
	speech     int // frames por encima del umbral de silencio: lo que dura la voz de verdad
	buf        []int16
	pre        [][]int16
	frames     int
}

// NewSegmenter crea un segmentador para audio a sampleRate Hz.
func NewSegmenter(sampleRate int) *Segmenter {
	return &Segmenter{
		hangoverFrames: 23, // ~460 ms de silencio cierran el enunciado (menos latencia percibida)
		maxFrames:      400,                   // ~8 s máximo por enunciado
		minSamples:     sampleRate * 35 / 100, // ~0,35 s de voz real: una orden corta y rápida no se descarta
		preFrames:      15,                    // ~300 ms de pre-roll: el ataque suave de la primera sílaba no se pierde
		noiseFloor:     0.001,
	}
}

func rms(frame []int16) float64 {
	if len(frame) == 0 {
		return 0
	}
	var sum float64
	for _, s := range frame {
		v := float64(s) / 32768.0
		sum += v * v
	}
	return math.Sqrt(sum / float64(len(frame)))
}

// Los suelos son bajos a propósito: un micrófono de escritorio graba la voz a
// RMS ~0,01 por frame (medido: p90=0,011 en voz real con este micrófono), así
// que un suelo de 0,02 dejaría el gate prácticamente sordo. La adaptación al
// ruido manda; el suelo solo evita disparos con ruido digital casi nulo.
func (s *Segmenter) speechThreshold() float64 {
	return math.Max(0.004, s.noiseFloor*3.5)
}

func (s *Segmenter) silenceThreshold() float64 {
	return math.Max(0.0025, s.noiseFloor*2)
}

// Process consume un frame y devuelve el enunciado completo cuando termina.
func (s *Segmenter) Process(frame []int16) ([]int16, bool) {
	level := rms(frame)
	if !s.inSpeech {
		if level <= s.speechThreshold() {
			s.noiseFloor = 0.995*s.noiseFloor + 0.005*level
			// Anillo de pre-roll: los frames suaves previos al disparo (el ataque
			// de «Reci…») quedan dentro del enunciado en vez de perderse.
			s.pre = append(s.pre, append([]int16(nil), frame...))
			if len(s.pre) > s.preFrames {
				s.pre = s.pre[len(s.pre)-s.preFrames:]
			}
			return nil, false
		}
		s.inSpeech = true
		s.silence = 0
		s.speech = 0
		s.buf = s.buf[:0]
		for _, pf := range s.pre {
			s.buf = append(s.buf, pf...)
		}
		s.pre = s.pre[:0]
		s.frames = len(s.buf) / FrameSamples
	}
	s.buf = append(s.buf, frame...)
	s.frames++
	if level <= s.silenceThreshold() {
		s.silence++
	} else {
		s.silence = 0
		s.speech++
	}
	if s.silence >= s.hangoverFrames || s.frames >= s.maxFrames {
		out := append([]int16(nil), s.buf...)
		speechSamples := s.speech * FrameSamples
		s.inSpeech = false
		s.silence = 0
		s.speech = 0
		s.buf = s.buf[:0]
		s.frames = 0
		if speechSamples < s.minSamples {
			return nil, false // clics y golpes cortos no se transcriben (el silencio de cierre no cuenta)
		}
		return out, true
	}
	return nil, false
}
