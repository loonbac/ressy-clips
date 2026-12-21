package voice

import (
	"slices"
	"testing"
)

func TestWhisperEnvCapsThreadsWithoutOverridingUser(t *testing.T) {
	got := whisperEnv([]string{"PATH=/usr/bin"})
	if !slices.Contains(got, "OPENBLAS_NUM_THREADS=2") {
		t.Fatalf("falta OPENBLAS_NUM_THREADS=2: %v", got)
	}
	if !slices.Contains(got, "OMP_NUM_THREADS=2") {
		t.Fatalf("falta OMP_NUM_THREADS=2: %v", got)
	}

	custom := whisperEnv([]string{"OPENBLAS_NUM_THREADS=4", "OMP_NUM_THREADS=1"})
	if !slices.Contains(custom, "OPENBLAS_NUM_THREADS=4") || slices.Contains(custom, "OPENBLAS_NUM_THREADS=2") {
		t.Fatalf("no debe pisar OPENBLAS_NUM_THREADS del usuario: %v", custom)
	}
	if !slices.Contains(custom, "OMP_NUM_THREADS=1") || slices.Contains(custom, "OMP_NUM_THREADS=2") {
		t.Fatalf("no debe pisar OMP_NUM_THREADS del usuario: %v", custom)
	}
}
