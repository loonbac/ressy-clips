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
	// Voz grave (100 Hz y 120 Hz, lag 133-160 en frames de 320 muestras):
	// la autocorrelación normalizada por energía solapada no debe sesgar
	// contra tonos graves de voz masculina relajada.
	for _, f0 := range []float64{100, 120} {
		var low []int16
		for i := 0; i < 40; i++ {
			if i%9 < 6 {
				f := make([]int16, FrameSamples)
				for j := range f {
					sec := float64(j) / float64(DefaultSampleRate)
					f[j] = int16(5000*math.Sin(2*math.Pi*f0*sec) + 2000*math.Sin(2*math.Pi*2*f0*sec))
				}
				low = append(low, f...)
			} else {
				low = append(low, speechLikeFrame(rng, false)...)
			}
		}
		if !hasVoicedStructure(low) {
			t.Fatalf("voz grave %.0f Hz debe pasar hasVoicedStructure", f0)
		}
	}
	// Voz suave/baja (hablando bajito de noche): amplitud reducida pero con
	// estructura periódica clara.
	quiet := make([]int16, len(speech))
	for i, s := range speech {
		quiet[i] = int16(float64(s) * 0.08)
	}
	if !hasVoicedStructure(quiet) {
		t.Fatal("voz baja/suave debe pasar hasVoicedStructure")
	}
}

func TestSyllableNucleiGate(t *testing.T) {
	rng := rand.New(rand.NewSource(9))
	// Una sola ráfaga de ruido (carraspera sintética): 1 núcleo.
	var burst []int16
	for i := 0; i < 18; i++ {
		frame := speechLikeFrame(rng, false)
		scale := math.Exp(-float64(i) / 6)
		for j := range frame {
			frame[j] = int16(float64(frame[j]) * scale)
		}
		burst = append(burst, frame...)
	}
	for i := 0; i < 50; i++ {
		burst = append(burst, constFrame(0)...)
	}
	if n := syllableNuclei(burst); n >= 3 {
		t.Fatalf("ráfaga única: %d núcleos, quiero <3", n)
	}
	// pseudo-voz: varios núcleos silábicos.
	var speech []int16
	for i := 0; i < 90; i++ {
		speech = append(speech, speechLikeFrame(rng, i%9 < 6)...)
	}
	if n := syllableNuclei(speech); n < 3 {
		t.Fatalf("voz: %d núcleos, quiero >=3", n)
	}
	quiet := append([]int16(nil), speech...)
	for i := range quiet {
		quiet[i] = int16(float64(quiet[i]) * 0.12)
	}
	if n := syllableNuclei(quiet); n < 3 {
		t.Fatalf("voz baja: %d núcleos, quiero >=3", n)
	}
}
