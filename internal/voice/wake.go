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
	if wt.Threshold <= 0 || wt.Threshold > 100 || wt.WindowS < 0.1 || wt.WindowS > 2 {
		return fmt.Errorf("umbral/ventana absurdos (threshold=%v window_s=%v)", wt.Threshold, wt.WindowS)
	}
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

// wakeProfileStats resume la forma del valle de distancia alrededor del
// mínimo: plateauMean es la media de las distancias en las ventanas
// [argmin-2, argmin+2] (clamped) y width28 es el número de ventanas
// contiguas alrededor del argmin con dist < 28. Un wake real deja un valle
// ancho y sostenido; un match espurio suele ser un dip estrecho.
func wakeProfileStats(dists []float64) (plateauMean float64, width28 int) {
	if len(dists) == 0 {
		return math.Inf(1), 0
	}
	argmin := 0
	for i := 1; i < len(dists); i++ {
		if dists[i] < dists[argmin] {
			argmin = i
		}
	}
	lo := argmin - 2
	if lo < 0 {
		lo = 0
	}
	hi := argmin + 3
	if hi > len(dists) {
		hi = len(dists)
	}
	var sum float64
	for _, d := range dists[lo:hi] {
		sum += d
	}
	plateauMean = sum / float64(hi-lo)
	if dists[argmin] < 28 {
		width28 = 1
		for i := argmin - 1; i >= 0 && dists[i] < 28; i-- {
			width28++
		}
		for i := argmin + 1; i < len(dists) && dists[i] < 28; i++ {
			width28++
		}
	}
	return plateauMean, width28
}

// wakeLikely dice si en algún punto del enunciado suena «Ressy» en esta voz.
// Desliza la ventana de 0,5 s cada 50 ms sobre TODO el enunciado (como los
// motores de wake-word en streaming): la palabra puede caer a mitad de un
// segmento largo mezclado con audio ambiente, no solo al inicio. Cada ventana
// lleva su propia normalización MFCC (igual que las plantillas).
func wakeLikely(samples []int16) bool {
	_, _, ok, _, _ := wakeOffset(samples)
	return ok
}

// wakeOffset barre el enunciado completo con ventana de 0,5 s cada 50 ms
// sobre los frames MFCC calculados una sola vez (normalizando cada ventana
// por su propia media, igual que las plantillas). Devuelve el desplazamiento
// en samples de la mejor ventana, su distancia mínima, si baja del umbral, y
// estadísticas del valle (plateauMean, width28) para diagnóstico/gates.
func wakeOffset(samples []int16) (offsetSamples int, minDist float64, ok bool, plateauMean float64, width28 int) {
	wt, err := loadWakeTemplates()
	if err != nil || len(wt.Templates) == 0 {
		return 0, math.Inf(1), false, math.Inf(1), 0
	}
	frames := mfccRaw(samples)
	if len(frames) < 24 {
		return 0, math.Inf(1), false, math.Inf(1), 0
	}
	winFrames := len(wt.Templates[0])
	best := math.Inf(1)
	bestOff := 0
	var profile []float64
	for off := 0; off+winFrames/2 <= len(frames); off += 5 {
		end := off + winFrames
		if end > len(frames) {
			end = len(frames)
		}
		sub := normalizeFrames(frames[off:end])
		dmin := math.Inf(1)
		for _, tmpl := range wt.Templates {
			if d := dtwDistance(sub, tmpl); d < dmin {
				dmin = d
			}
		}
		profile = append(profile, dmin)
		if dmin < best {
			best = dmin
			bestOff = off * hopSamples
		}
	}
	plateauMean, width28 = wakeProfileStats(profile)
	return bestOff, best, best < wt.Threshold, plateauMean, width28
}

const hopSamples = 160

// normalizeFrames resta la media por coeficiente de una ventana de frames.
func normalizeFrames(frames [][]float64) [][]float64 {
	if len(frames) == 0 {
		return frames
	}
	means := make([]float64, len(frames[0]))
	for _, f := range frames {
		for j := range f {
			means[j] += f[j]
		}
	}
	out := make([][]float64, len(frames))
	for i, f := range frames {
		row := make([]float64, len(f))
		for j := range f {
			row[j] = f[j] - means[j]/float64(len(frames))
		}
		out[i] = row
	}
	return out
}

type melBankData struct {
	hann    []float64
	filters [][fftSizeConst/2 + 1]float64
}

const fftSizeConst = 512

var getMelBank = sync.OnceValues(func() (melBankData, error) {
	const winSize = 400
	hann := make([]float64, winSize)
	for n := range hann {
		hann[n] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(n)/float64(winSize-1))
	}
	hz2mel := func(f float64) float64 { return 2595 * math.Log10(1+f/700) }
	mel2hz := func(m float64) float64 { return 700 * (math.Pow(10, m/2595) - 1) }
	lo, hi := hz2mel(0), hz2mel(float64(DefaultSampleRate)/2)
	bins := make([]int, 28)
	for k := range bins {
		f := mel2hz(lo + (hi-lo)*float64(k)/27)
		bins[k] = int(math.Round(f * fftSizeConst / float64(DefaultSampleRate)))
	}
	filters := make([][fftSizeConst/2 + 1]float64, 26)
	for m := 0; m < 26; m++ {
		a, b, c := bins[m], bins[m+1], bins[m+2]
		for k := a; k < b && k < len(filters[m]); k++ {
			filters[m][k] = float64(k-a) / float64(max(b-a, 1))
		}
		for k := b; k < c && k < len(filters[m]); k++ {
			filters[m][k] = float64(c-k) / float64(max(c-b, 1))
		}
	}
	return melBankData{hann: hann, filters: filters}, nil
})

func melBank() melBankData {
	bank, err := getMelBank()
	if err != nil {
		panic(err)
	}
	return bank
}

func mfcc(samples []int16) [][]float64 {
	return normalizeFrames(mfccRaw(samples))
}

func mfccRaw(samples []int16) [][]float64 {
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
	hann := melBank().hann
	filters := melBank().filters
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
