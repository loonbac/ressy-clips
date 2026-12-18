package feedback

import (
	"strings"
	"testing"
)

func TestToneArgsDistinctPerKind(t *testing.T) {
	det := strings.Join(toneArgs(Detection), " ")
	suc := strings.Join(toneArgs(Success), " ")
	errArgs := strings.Join(toneArgs(Error), " ")
	if !strings.Contains(det, "880") {
		t.Fatalf("detección sin su tono agudo: %s", det)
	}
	if !strings.Contains(suc, "659.25") || !strings.Contains(suc, "987.77") {
		t.Fatalf("éxito sin los dos tonos ascendentes: %s", suc)
	}
	if !strings.Contains(errArgs, "160") {
		t.Fatalf("error sin tono bajo: %s", errArgs)
	}
}

func TestToneArgsToDefaultSink(t *testing.T) {
	for _, kind := range []Kind{Detection, Success, Error} {
		args := toneArgs(kind)
		if args[len(args)-2] != "pulse" || args[len(args)-1] != "default" {
			t.Fatalf("kind %v no suena por el sink por defecto: %v", kind, args)
		}
	}
}
