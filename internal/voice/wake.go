package voice

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"sync"
)

// Wake-word acústico personal: plantillas MFCC de «Ressy» en la voz del
// usuario (tools/generate_wake_templates.py), comparadas por DTW contra los
// primeros 0,5 s del enunciado. Medido sobre grabaciones reales: frases
// normales a distancia 13–17 de sus plantillas; tarareo, carraspera y ambiente
// a >=29. Umbral 22 en medio. Si el wake confirma, el prompt de órdenes basta
// como única pasada ASR; si no, mandan las compuertas acústicas previas y la
// confirmación sin sesgo como respaldo.

//go:embed wake_templates.json
var wakeTemplatesJSON []byte

type wakeTemplates struct {
	WindowS   float64       `json:"window_s"`
	Threshold float64       `json:"threshold"`
	Templates [][][]float64 `json:"templates"`
}

var loadWakeTemplates = sync.OnceValues(func() (wakeTemplates, error) {
	var wt wakeTemplates
	if err := json.Unmarshal(wakeTemplatesJSON, &wt); err != nil {
		log.Printf("plantillas wake inválidas: %v (se usa la confirmación sin sesgo)", err)
		return wt, err
	}
	if err := validateTemplates(wt); err != nil {
		log.Printf("plantillas wake inválidas: %v (se usa la confirmación sin sesgo)", err)
		return wt, err
	}
	return wt, nil
})

// validateTemplates exige la forma que el DTW indexa: ninguna plantilla vacía
// ni frames con coeficientes distintos de 12, para fallar cerrado (sin wake)
// en vez de paniquear con una plantilla mal generada.
func validateTemplates(wt wakeTemplates) error {
	if len(wt.Templates) == 0 {
		return fmt.Errorf("sin plantillas")
	}
	for ti, tmpl := range wt.Templates {
		if len(tmpl) < 10 {
			return fmt.Errorf("plantilla %d con %d frames", ti, len(tmpl))
		}
		for fi, frame := range tmpl {
			if len(frame) != 12 {
				return fmt.Errorf("plantilla %d frame %d con %d coeficientes", ti, fi, len(frame))
			}
		}
	}
	return nil
}

// wakeLikely dice si el inicio del enunciado suena a «Ressy» en esta voz.
func wakeLikely(samples []int16) bool {
	wt, err := loadWakeTemplates()
	if err != nil || len(wt.Templates) == 0 {
		return false
	}
	// Deslizar la ventana sobre el primer segundo del enunciado: el ataque de
	// la palabra no siempre cae en el primer frame activo (pre-roll, ruido
	// previo, umbral adaptativo) y el DTW necesita la alineación.
	winN := int(wt.WindowS * DefaultSampleRate)
	first := firstActive(samples)
	if first < 0 {
		return false
	}
	best := math.Inf(1)
	for off := 0; off <= DefaultSampleRate; off += 1600 {
		start := first + off
		if start >= len(samples) {
			break
		}
		end := start + winN
		if end > len(samples) {
			end = len(samples)
		}
		if end-start < winN/2 {
			break
		}
		feat := mfcc(samples[start:end])
		for _, tmpl := range wt.Templates {
			if d := dtwDistance(feat, tmpl); d < best {
				best = d
			}
		}
		if best < wt.Threshold {
			return true
		}
	}
	return best < wt.Threshold
}

// firstActive devuelve el índice del primer frame con RMS > 0,003, o -1.
func firstActive(samples []int16) int {
	const frame = FrameSamples
	for i := 0; i+frame <= len(samples); i += frame {
		var sq float64
		for _, s := range samples[i : i+frame] {
			v := float64(s) / 32768.0
			sq += v * v
		}
		if math.Sqrt(sq/float64(frame)) > 0.003 {
			return i
		}
	}
	return -1
}

// mfccReplica extrae 12 MFCC con los parámetros exactos del prototipo:
// pre-énfasis 0.97, frames 400/160, Hann simétrica, FFT 512, 26 bandas mel,
// DCT-II (c1..c12) y normalización por media del segmento.
func mfcc(samples []int16) [][]float64 {
	const (
		winSize  = 400
		hop      = 160
		fftSize  = 512
		numMel   = 26
		numCoeff = 12
	)
	if len(samples) == 0 {
		return nil
	}
	x := make([]float64, len(samples))
	for i, s := range samples {
		x[i] = float64(s) / 32768.0
	}
	pre := make([]float64, len(x))
	for i := range x {
		if i == 0 {
			pre[i] = x[i]
		} else {
			pre[i] = x[i] - 0.97*x[i-1]
		}
	}
	hann := make([]float64, winSize)
	for n := range hann {
		hann[n] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(n)/float64(winSize-1))
	}
	// Banco mel triangular (26 filtros sobre 257 bins).
	hz2mel := func(f float64) float64 { return 2595 * math.Log10(1+f/700) }
	mel2hz := func(m float64) float64 { return 700 * (math.Pow(10, m/2595) - 1) }
	lo, hi := hz2mel(0), hz2mel(float64(DefaultSampleRate)/2)
	bins := make([]int, numMel+2)
	for k := range bins {
		f := mel2hz(lo + (hi-lo)*float64(k)/float64(numMel+1))
		bins[k] = int(math.Round(f * fftSize / float64(DefaultSampleRate)))
	}
	filters := make([][fftSize/2 + 1]float64, numMel)
	for m := 0; m < numMel; m++ {
		a, b, c := bins[m], bins[m+1], bins[m+2]
		for k := a; k < b && k < len(filters[m]); k++ {
			filters[m][k] = float64(k-a) / float64(max(b-a, 1))
		}
		for k := b; k < c && k < len(filters[m]); k++ {
			filters[m][k] = float64(c-k) / float64(max(c-b, 1))
		}
	}

	var feats [][]float64
	buf := make([]complex128, fftSize)
	for start := 0; start+winSize <= len(pre); start += hop {
		for i := range buf {
			buf[i] = 0
		}
		for i := 0; i < winSize; i++ {
			buf[i] = complex(pre[start+i]*hann[i], 0)
		}
		fft512(buf)
		logmel := make([]float64, numMel)
		for m := 0; m < numMel; m++ {
			var e float64
			for k := 0; k < fftSize/2+1; k++ {
				r, im := real(buf[k]), imag(buf[k])
				e += (r*r + im*im) * filters[m][k]
			}
			logmel[m] = math.Log(math.Max(e, 1e-10))
		}
		coeff := make([]float64, numCoeff)
		for n := 1; n <= numCoeff; n++ {
			var sum float64
			for k := 0; k < numMel; k++ {
				sum += logmel[k] * math.Cos(math.Pi*float64(n)*(float64(k)+0.5)/float64(numMel))
			}
			coeff[n-1] = sum
		}
		feats = append(feats, coeff)
	}
	if len(feats) == 0 {
		return nil
	}
	// Normalización por media (como el prototipo).
	means := make([]float64, numCoeff)
	for _, f := range feats {
		for j := range f {
			means[j] += f[j]
		}
	}
	for j := range means {
		means[j] /= float64(len(feats))
	}
	for i := range feats {
		for j := range feats[i] {
			feats[i][j] -= means[j]
		}
	}
	return feats
}

func fft512(a []complex128) {
	n := len(a)
	for i, j := 1, 0; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j |= bit
		if i < j {
			a[i], a[j] = a[j], a[i]
		}
	}
	for length := 2; length <= n; length <<= 1 {
		ang := -2 * math.Pi / float64(length)
		wlen := complex(math.Cos(ang), math.Sin(ang))
		for i := 0; i < n; i += length {
			w := complex(1, 0)
			for k := 0; k < length/2; k++ {
				u := a[i+k]
				v := a[i+k+length/2] * w
				a[i+k] = u + v
				a[i+k+length/2] = u - v
				w *= wlen
			}
		}
	}
}

func dtwDistance(a, b [][]float64) float64 {
	n, m := len(a), len(b)
	if n == 0 || m == 0 {
		return math.Inf(1)
	}
	prev := make([]float64, m+1)
	cur := make([]float64, m+1)
	for j := range prev {
		prev[j] = math.Inf(1)
	}
	prev[0] = 0
	for i := 1; i <= n; i++ {
		cur[0] = math.Inf(1)
		for j := 1; j <= m; j++ {
			var sq float64
			for k := range a[i-1] {
				d := a[i-1][k] - b[j-1][k]
				sq += d * d
			}
			best := prev[j]
			if cur[j-1] < best {
				best = cur[j-1]
			}
			if prev[j-1] < best {
				best = prev[j-1]
			}
			cur[j] = math.Sqrt(sq) + best
		}
		prev, cur = cur, prev
	}
	return prev[m] / float64(max(n, m))
}
