package voice

import (
	"math"
	"math/rand"
	"testing"
)

func TestDTWIdenticalIsZero(t *testing.T) {
	a := [][]float64{{1, 2}, {3, 4}, {5, 6}}
	if d := dtwDistance(a, a); d != 0 {
		t.Fatalf("DTW idéntico = %v, quiero 0", d)
	}
}

func TestWakeLikelyRejectsNonSpeech(t *testing.T) {
	if wakeLikely(nil) {
		t.Fatal("vacío no debe ser wake")
	}
	if wakeLikely(make([]int16, 16000)) {
		t.Fatal("silencio no debe ser wake")
	}
	// Tono puro (tarareo) y ruido (carraspera): lejos de las plantillas.
	sine := make([]int16, 16000)
	for i := range sine {
		sine[i] = int16(12000 * math.Sin(2*math.Pi*220*float64(i)/float64(DefaultSampleRate)))
	}
	if wakeLikely(sine) {
		t.Fatal("un tono puro no debe ser wake")
	}
	rng := rand.New(rand.NewSource(3))
	noise := make([]int16, 16000)
	for i := range noise {
		noise[i] = int16(rng.Intn(20001) - 10000)
	}
	if wakeLikely(noise) {
		t.Fatal("el ruido no debe ser wake")
	}
}

func TestWakeTemplatesLoaded(t *testing.T) {
	wt, err := loadWakeTemplates()
	if err != nil {
		t.Fatal(err)
	}
	if len(wt.Templates) != 18 || wt.Threshold <= 0 {
		t.Fatalf("plantillas inesperadas: %d (umbral %v)", len(wt.Templates), wt.Threshold)
	}
}

func TestValidateTemplatesRejectsMalformed(t *testing.T) {
	bad := wakeTemplates{WindowS: 0.5, Threshold: 22, Templates: [][][]float64{{{1, 2, 3}}}}
	if err := validateTemplates(bad); err == nil {
		t.Fatal("plantilla corta debe rechazarse")
	}
	good := wakeTemplates{WindowS: 0.5, Threshold: 22, Templates: [][][]float64{make([][]float64, 20)}}
	for i := range good.Templates[0] {
		good.Templates[0][i] = make([]float64, 12)
	}
	if err := validateTemplates(good); err != nil {
		t.Fatalf("plantilla bien formada rechazada: %v", err)
	}
}
