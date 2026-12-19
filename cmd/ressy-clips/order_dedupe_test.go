package main

import (
	"testing"
	"time"
)

// Una repetición inmediata de la misma orden (p. ej. porque el gate tarda
// ~5s en confirmar y el usuario repite la frase) no debe guardar un segundo
// clip. La ventana de dedupe es de 10 s sobre el fin del enunciado.
func TestOrderDedupeSuppressesImmediateRepeat(t *testing.T) {
	var d orderDedupe
	t0 := time.Date(2026, 12, 19, 13, 27, 0, 0, time.UTC)
	if !d.allowFor(t0, 15*time.Second) {
		t.Fatal("la primera orden debe pasar")
	}
	d.mark(t0, 15*time.Second)
	if d.allowFor(t0.Add(7*time.Second), 15*time.Second) {
		t.Fatal("la repetición a los 7 s debe suprimirse")
	}
	if !d.allowFor(t0.Add(11*time.Second), 15*time.Second) {
		t.Fatal("una orden nueva pasada la ventana debe pasar")
	}
}

// Una orden de duración distinta no es una repetición: debe pasar.
func TestOrderDedupeAllowsDifferentDuration(t *testing.T) {
	var d orderDedupe
	t0 := time.Date(2026, 12, 19, 13, 27, 0, 0, time.UTC)
	d.mark(t0, 15*time.Second)
	if !d.allowFor(t0.Add(7*time.Second), 30*time.Second) {
		t.Fatal("una duración distinta no es repetición")
	}
	if d.allowFor(t0.Add(7*time.Second), 15*time.Second) {
		t.Fatal("la misma duración dentro de la ventana es repetición")
	}
}

// La ventana se mide desde el fin del enunciado, no desde cuándo se marcó.
func TestOrderDedupeWindowFromUtteranceEnd(t *testing.T) {
	var d orderDedupe
	end := time.Date(2026, 12, 19, 13, 27, 0, 0, time.UTC)
	d.mark(end, 15*time.Second)
	if d.allowFor(end.Add(9*time.Second), 15*time.Second) {
		t.Fatal("dentro de la ventana debe suprimir")
	}
	if !d.allowFor(end.Add(10*time.Second+time.Millisecond), 15*time.Second) {
		t.Fatal("pasada la ventana debe permitir")
	}
}

func TestOrderDedupeZeroValueAllows(t *testing.T) {
	var d orderDedupe
	if !d.allowFor(time.Now(), 30*time.Second) {
		t.Fatal("el valor cero debe permitir la primera orden")
	}
}
