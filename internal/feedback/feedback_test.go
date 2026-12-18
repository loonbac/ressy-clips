package feedback

import (
	"encoding/binary"
	"testing"
)

func TestSingleClipSoundIsValidWAV48kWithTail(t *testing.T) {
	data, err := soundData(Success)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 10000 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		t.Fatalf("WAV inválido (%d bytes)", len(data))
	}
	if sr := binary.LittleEndian.Uint32(data[24:28]); sr != 48000 {
		t.Fatalf("sample rate %d, quiero 48000", sr)
	}
	// Margen de fin: el archivo dura ~1 s (cola de decaimiento incluida).
	if seconds := float64(len(data)-44) / 2 / 48000; seconds < 0.8 || seconds > 1.2 {
		t.Fatalf("duración %.2fs fuera de 0,8-1,2s", seconds)
	}
}

func TestOnlySuccessHasSound(t *testing.T) {
	if _, ok := beepFile(Success); !ok {
		t.Fatal("Success debe tener el sonido único del proceso")
	}
	for _, kind := range []Kind{Detection, Error} {
		if _, ok := beepFile(kind); ok {
			t.Fatalf("kind %v no debe sonar (un solo anuncio sonoro por proceso)", kind)
		}
	}
}

func TestPlayArgsToDefaultSink(t *testing.T) {
	args := playArgs()
	if args[len(args)-2] != "pulse" || args[len(args)-1] != "default" {
		t.Fatalf("no suena por el sink por defecto: %v", args)
	}
}
