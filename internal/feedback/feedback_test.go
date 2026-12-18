package feedback

import (
	"encoding/binary"
	"testing"
)

func TestEmbeddedSoundsAreValidWAV48k(t *testing.T) {
	for _, kind := range []Kind{Detection, Success, Error} {
		data, err := soundData(kind)
		if err != nil {
			t.Fatalf("kind %v: %v", kind, err)
		}
		if len(data) < 10000 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
			t.Fatalf("kind %v: WAV inválido (%d bytes)", kind, len(data))
		}
		if sr := binary.LittleEndian.Uint32(data[24:28]); sr != 48000 {
			t.Fatalf("kind %v: sample rate %d, quiero 48000", kind, sr)
		}
	}
}

func TestPlayArgsToDefaultSink(t *testing.T) {
	args := playArgs()
	if args[len(args)-2] != "pulse" || args[len(args)-1] != "default" {
		t.Fatalf("no suena por el sink por defecto: %v", args)
	}
}
