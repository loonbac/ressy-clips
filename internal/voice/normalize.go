package voice

import "math"

// Nivel objetivo por enunciado para el ASR. La voz real de un micrófono de
// escritorio llega a RMS ~0,01 (medido), muy por debajo de lo cómodo para
// whisper; cerca del micrófono puede llegar a picos altos. Se escala cada
// enunciado a este punto sin recortar nunca por encima del techo de pico.
const (
	normalizeTargetRMS = 0.06
	normalizeMaxGain   = 16.0 // +24 dB máximo: el ruido puro no se infla a voz
	normalizeCeiling   = 0.95 // pico máximo tras escalar, en escala completa
)

// normalizeUtterance escala el enunciado a RMS objetivo con tope de pico.
// Lejos del micrófono sube la ganancia; cerca la baja. Nunca recorta más allá
// del techo: si el pico mandaba, manda el pico.
func normalizeUtterance(samples []int16) {
	if len(samples) == 0 {
		return
	}
	var sumSq float64
	peak := 0
	for _, s := range samples {
		v := float64(s) / 32768.0
		sumSq += v * v
		if a := absSample(s); a > peak {
			peak = a
		}
	}
	rms := math.Sqrt(sumSq / float64(len(samples)))
	if rms == 0 || peak == 0 {
		return
	}
	gain := normalizeTargetRMS / rms
	if gain > normalizeMaxGain {
		gain = normalizeMaxGain
	}
	if maxByPeak := normalizeCeiling * 32767 / float64(peak); gain > maxByPeak {
		gain = maxByPeak
	}
	if gain == 1 {
		return
	}
	for i, s := range samples {
		v := float64(s) * gain
		switch {
		case v > 32767:
			v = 32767
		case v < -32767:
			v = -32767
		}
		samples[i] = int16(v)
	}
}

func absSample(s int16) int {
	if s < 0 {
		return -int(s)
	}
	return int(s)
}
