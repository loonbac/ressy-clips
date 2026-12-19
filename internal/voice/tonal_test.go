package voice

import (
	"math"
	"math/rand"
	"testing"
)

// speechLikeFrame genera un frame pseudo-hablado: tonos con armónicos
// (voiced) alternando con ruido (consonantes), como la voz real.
func speechLikeFrame(rng *rand.Rand, voiced bool) []int16 {
	f := make([]int16, FrameSamples)
	for i := range f {
		if voiced {
			t := float64(i) / float64(DefaultSampleRate)
			f[i] = int16(7000*math.Sin(2*math.Pi*160*t) + 3000*math.Sin(2*math.Pi*320*t))
		} else {
			f[i] = int16(rng.Intn(10001) - 5000)
		}
	}
	return f
}

func TestHasVoicedStructure(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	// Ruido aperiódico (carraspera): sin estructura voceada.
	noise := make([]int16, 0, FrameSamples*50)
	for i := 0; i < 50; i++ {
		noise = append(noise, speechLikeFrame(rng, false)...)
	}
	if hasVoicedStructure(noise) {
		t.Fatal("el ruido aperiódico no debe tener estructura de voz")
	}
	// Voz: mezcla de frames periódicos y de ruido.
	var speech []int16
	for i := 0; i < 40; i++ {
		speech = append(speech, speechLikeFrame(rng, i%9 < 6)...)
	}
	if !hasVoicedStructure(speech) {
		t.Fatal("la voz (tonos + consonantes) sí tiene estructura voceada")
	}
	// Silencio: sin frames activos no hay estructura.
	if hasVoicedStructure(make([]int16, FrameSamples*50)) {
		t.Fatal("el silencio no debe pasar el gate")
	}
}
