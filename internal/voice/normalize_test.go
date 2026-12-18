package voice

import (
	"math"
	"testing"
)

func constSamples(amp int16, n int) []int16 {
	s := make([]int16, n)
	for i := range s {
		s[i] = amp
	}
	return s
}

func peakOf(samples []int16) int {
	peak := 0
	for _, s := range samples {
		if a := absSample(s); a > peak {
			peak = a
		}
	}
	return peak
}

func TestNormalizeQuietSpeechRaisesLevel(t *testing.T) {
	// Voz lejana estilo micrófono de escritorio: amp 350 (RMS ~0,011, pico 1 % FS).
	samples := constSamples(350, 16000)
	normalizeUtterance(samples)
	if got := rms(samples); math.Abs(got-normalizeTargetRMS) > 0.01 {
		t.Fatalf("RMS tras normalizar = %.4f, quiero ~%.2f", got, normalizeTargetRMS)
	}
	if peakOf(samples) > 31129 {
		t.Fatalf("pico por encima del techo: %d", peakOf(samples))
	}
}

func TestNormalizeLoudSpeechLowersWithoutClipping(t *testing.T) {
	samples := constSamples(30000, 16000)
	normalizeUtterance(samples)
	if peakOf(samples) > 31129 {
		t.Fatalf("pico por encima del techo: %d", peakOf(samples))
	}
	if got := rms(samples); got > 0.1 {
		t.Fatalf("la voz fuerte no se bajó: RMS %.4f", got)
	}
}

func TestNormalizeCapsGainOnNoise(t *testing.T) {
	samples := constSamples(10, 16000)
	normalizeUtterance(samples)
	if peakOf(samples) > 16*10 {
		t.Fatalf("ganancia sin tope: pico %d", peakOf(samples))
	}
}

func TestNormalizeSilenceUnchanged(t *testing.T) {
	samples := constSamples(0, 1600)
	normalizeUtterance(samples)
	if peakOf(samples) != 0 {
		t.Fatalf("el silencio cambió: pico %d", peakOf(samples))
	}
}
