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
