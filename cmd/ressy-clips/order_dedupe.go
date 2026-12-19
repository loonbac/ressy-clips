package main

import (
	"sync"
	"time"
)

// dedupeWindow es el margen en que una misma orden (misma duración, mismo fin
// de enunciado cercano) se considera repetición y no se guarda otro clip.
// El gate de la vía rápida tarda ~5,6 s en confirmar (un ASR small); el
// usuario repite la frase al no ver reacción, y eso entra como segunda orden.
const dedupeWindow = 10 * time.Second

// orderDedupe suprime repeticiones inmediatas de la misma orden. Guarda el
// último fin de enunciado aceptado y su duración; allowFor compara ambos.
type orderDedupe struct {
	mu       sync.Mutex
	lastEnd  time.Time
	lastDur  time.Duration
	haveLast bool
}

// allowFor dice si una orden de duración dur puede proceder en end. Es
// repetición si cae dentro de la ventana y tiene la misma duración.
func (d *orderDedupe) allowFor(end time.Time, dur time.Duration) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.haveLast {
		return true
	}
	if end.Before(d.lastEnd) {
		return true
	}
	if end.Sub(d.lastEnd) > dedupeWindow {
		return true
	}
	return d.lastDur != dur
}

// mark registra la orden aceptada en end con duración dur.
func (d *orderDedupe) mark(end time.Time, dur time.Duration) {
	d.mu.Lock()
	d.lastEnd = end
	d.lastDur = dur
	d.haveLast = true
	d.mu.Unlock()
}
