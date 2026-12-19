package voice

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// Regresión con grabaciones reales del usuario: las frases «esto», «eso»,
// «saca un clip» y «cuarenta segundos» deben despertar el wake tras pasar por
// el segmentador; el tarareo y la carraspera sintética, no. Los WAV de voz
// real NO se versionan (dato biométrico en repo público): se leen de
// $RESSY_WAKE_FIXTURES_DIR cuando existe (desarrollo local); sin la variable,
// el test se salta.

func fixturesDir(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("RESSY_WAKE_FIXTURES_DIR")
	if dir == "" {
		t.Skip("fixtures de voz real no versionados (exportar RESSY_WAKE_FIXTURES_DIR)")
	}
	return dir
}

func loadFixture(t *testing.T, name string) []int16 {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(fixturesDir(t), name))
	if err != nil {
		t.Fatal(err)
	}
	idx := -1
	for i := 0; i+4 <= len(data); i++ {
		if string(data[i:i+4]) == "data" {
			idx = i + 8
			break
		}
	}
	if idx < 0 {
		t.Fatalf("%s sin chunk data", name)
	}
	var samples []int16
	for i := idx; i+2 <= len(data); i += 2 {
		samples = append(samples, int16(binary.LittleEndian.Uint16(data[i:])))
	}
	return samples
}

func segmentUtterances(samples []int16) [][]int16 {
	seg := NewSegmenter(DefaultSampleRate)
	var out [][]int16
	feed := func(frame []int16) {
		if utt, done := seg.Process(frame); done {
			out = append(out, utt)
		}
	}
	for i := 0; i+FrameSamples <= len(samples); i += FrameSamples {
		feed(samples[i : i+FrameSamples])
	}
	for i := 0; i < 60; i++ {
		feed(make([]int16, FrameSamples))
	}
	return out
}

func TestWakeGateOnRealRecordings(t *testing.T) {
	positives := []string{"esto.wav", "eso.wav", "saca.wav", "cuarenta.wav"}
	for _, name := range positives {
		utts := segmentUtterances(loadFixture(t, name))
		okAny := false
		for _, utt := range utts {
			if wakeLikely(utt) {
				okAny = true
			}
		}
		if !okAny {
			t.Errorf("%s: ninguna utterance despertó el wake", name)
		}
	}
	negatives := []string{"hum.wav", "carraspera.wav"}
	for _, name := range negatives {
		utts := segmentUtterances(loadFixture(t, name))
		if len(utts) == 0 {
			t.Errorf("%s: el segmentador no emitió enunciados (negativo vacuo)", name)
		}
		for j, utt := range utts {
			if wakeLikely(utt) {
				t.Errorf("%s enunciado %d: falso positivo de wake", name, j)
			}
		}
	}
}
