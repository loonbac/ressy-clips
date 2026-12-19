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
		activeRMSMin = 0.003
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
		best := 0.0
		for lag := 40; lag <= 240; lag++ {
			var corr float64
			for j := 0; j+lag < len(centered); j++ {
				corr += centered[j] * centered[j+lag]
			}
			if v := corr / energy; v > best {
				best = v
			}
		}
		if best > 0.6 {
			voiced++
		}
	}
	return voiced >= minVoiced && active > 0 && float64(voiced)/float64(active) >= minFraction
}
