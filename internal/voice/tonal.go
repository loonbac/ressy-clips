package voice

import "math"

// isTonal detecta audio tonal sostenido (tarareo/cantar sin palabras) por su
// zero-crossing rate en frames activos: un tono casi senoidal cruza por cero
// muy pocas veces; la voz, con consonantes y formantes, cruza mucho más.
// Medido con grabaciones reales de este micrófono: tarareo ≤0,022 vs voz
// ≥0,083 de media por frame activo. Umbral en medio, con margen ×2 a cada lado.
func isTonal(samples []int16) bool {
	const (
		frameSize    = FrameSamples
		activeRMSMin = 0.003
		zcrMax       = 0.04
		minActive    = 5
	)
	var sum float64
	active := 0
	for i := 0; i+frameSize <= len(samples); i += frameSize {
		frame := samples[i : i+frameSize]
		var sq float64
		crossings := 0
		for j, s := range frame {
			v := float64(s) / 32768.0
			sq += v * v
			if j > 0 && (s < 0) != (frame[j-1] < 0) {
				crossings++
			}
		}
		if math.Sqrt(sq/float64(len(frame))) > activeRMSMin {
			sum += float64(crossings) / float64(len(frame)) / 2
			active++
		}
	}
	if active < minActive {
		return false
	}
	return sum/float64(active) < zcrMax
}

// hasVoicedStructure exige una fracción mínima de frames periódicos (voiced)
// entre los activos. Carrasperas, tos y ráfagas de ruido son aperiódicas
// (autocorrelación baja en todos sus frames); la voz hablada, incluso una
// orden rápida de 0,5 s, tiene >=30% de frames con pitch claro. Medido con
// grabaciones reales de este micrófono: ruido sintético tipo carraspera 0%
// voceado; frases reales >=33% de los frames activos. Sin estructura de voz
// no se gasta ASR (whisper con prompt alucina órdenes sobre el ruido).
func hasVoicedStructure(samples []int16) bool {
	const (
		frameSize    = FrameSamples
		activeRMSMin = 0.0015
		minVoiced    = 5
		minFraction  = 0.15
	)
	active, voiced := 0, 0
	for i := 0; i+frameSize <= len(samples); i += frameSize {
		frame := samples[i : i+frameSize]
		var mean float64
		for _, s := range frame {
			mean += float64(s)
		}
		mean /= float64(len(frame))
		var energy float64
		centered := make([]float64, len(frame))
		for j, s := range frame {
			centered[j] = float64(s) - mean
			energy += centered[j] * centered[j]
		}
		if energy == 0 || math.Sqrt(energy/float64(len(frame)))/32768.0 <= activeRMSMin {
			continue
		}
		active++
		// Autocorrelación normalizada por la energía de los tramos solapados
		// (corr / sqrt(e1*e2)): dividir por la energía total del frame sesgaba
		// por (N-lag)/N e impedía detectar voz grave (90-130 Hz, lag 123-177).
		best := 0.0
		for lag := 40; lag <= 240; lag++ {
			var corr, e1, e2 float64
			for j := 0; j+lag < len(centered); j++ {
				a, b := centered[j], centered[j+lag]
				corr += a * b
				e1 += a * a
				e2 += b * b
			}
			if e1 > 0 && e2 > 0 {
				if v := corr / math.Sqrt(e1*e2); v > best {
					best = v
				}
			}
		}
		if best > 0.6 {
			voiced++
		}
	}
	return voiced >= minVoiced && active > 0 && float64(voiced)/float64(active) >= minFraction
}

// syllableNuclei cuenta los picos de energía separados por >80 ms en la
// envolvente (RMS suavizado de 3 frames). Una orden hablada tiene varios
// núcleos silábicos (medido: 4-8 en frases reales de este micrófono); los
// sonidos impulsivos de una sola ráfaga (carraspera, tos, golpe, aplauso)
// tienen exactamente 1. El tarareo tiene muchos, pero ya lo frena el gate tonal.
func syllableNuclei(samples []int16) int {
	const frameSize = FrameSamples
	var rms []float64
	for i := 0; i+frameSize <= len(samples); i += frameSize {
		frame := samples[i : i+frameSize]
		var sq float64
		for _, s := range frame {
			v := float64(s) / 32768.0
			sq += v * v
		}
		rms = append(rms, math.Sqrt(sq/float64(len(frame))))
	}
	smooth := make([]float64, len(rms))
	for i := range rms {
		lo, hi := i-1, i+1
		if lo < 0 {
			lo = 0
		}
		if hi >= len(rms) {
			hi = len(rms) - 1
		}
		smooth[i] = (rms[lo] + rms[i] + rms[hi]) / float64(hi-lo+1)
	}
	// Umbral relativo al pico del propio enunciado: la voz lejana (todo el
	// enunciado bajo) conserva sus núcleos; un umbral absoluto la descartaría.
	peakMax := 0.0
	for _, v := range smooth {
		if v > peakMax {
			peakMax = v
		}
	}
	threshold := math.Max(0.0015, 0.15*peakMax)
	peaks, last := 0, -100
	for i := 1; i+1 < len(smooth); i++ {
		if smooth[i] > threshold && smooth[i] >= smooth[i-1] && smooth[i] >= smooth[i+1] && i-last > 4 {
			peaks++
			last = i
		}
	}
	return peaks
}

// hasSyllableStructure exige >=3 núcleos silábicos: por debajo de eso el
// enunciado es una ráfaga única (carraspera, tos, golpe), no una orden hablada.
func hasSyllableStructure(samples []int16) bool {
	return syllableNuclei(samples) >= 3
}
