package feedback

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"strings"
	"testing"
)

func TestSingleClipSoundIsValidWAV48kWithTail(t *testing.T) {
	data, err := soundData(Detection)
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
	if seconds := float64(len(data)-44) / 2 / 48000; seconds < 0.8 || seconds > 1.3 {
		t.Fatalf("duración %.2fs fuera de 0,8-1,2s", seconds)
	}
}

func TestBeepPolicyDetectionOnly(t *testing.T) {
	file, ok := beepFile(Detection)
	if !ok || file != "sounds/clip.wav" {
		t.Fatalf("Detection debe tener el sonido único: ok=%v file=%q", ok, file)
	}
	for _, kind := range []Kind{Success, Error} {
		if _, ok := beepFile(kind); ok {
			t.Fatalf("kind %v no debe sonar (solo se anuncia la detección)", kind)
		}
	}
}

func TestEmbeddedIconIsTransparentPNG512(t *testing.T) {
	data, err := soundsFS.ReadFile("icon.png")
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 512 || b.Dy() != 512 {
		t.Fatalf("icono %dx%d, quiero 512x512", b.Dx(), b.Dy())
	}
	if _, _, _, a := img.At(2, 2).RGBA(); a != 0 {
		t.Fatalf("la esquina debe ser transparente (chroma), alfa=%d", a>>8)
	}
	if _, _, _, a := img.At(256, 256).RGBA(); a>>8 != 255 {
		t.Fatalf("el centro debe ser opaco, alfa=%d", a>>8)
	}
}

func TestPlayArgsToDefaultSink(t *testing.T) {
	args := playArgs(80)
	if !strings.Contains(strings.Join(args, " "), "volume=0.80") {
		t.Fatalf("sin filtro de volumen: %v", args)
	}
	if args[len(args)-2] != "pulse" || args[len(args)-1] != "default" {
		t.Fatalf("no suena por el sink por defecto: %v", args)
	}
}
