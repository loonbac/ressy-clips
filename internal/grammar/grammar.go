// Package grammar convierte una transcripción en una orden de clip: exige el
// nombre «Ressy», una intención de clip y una duración (30 s por defecto).
package grammar

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

var (
	ErrNoWake             = errors.New("sin nombre de activación")
	ErrNoIntent           = errors.New("sin intención de clip")
	ErrDurationOutOfRange = errors.New("duración fuera de rango")
	ErrUnparsedDuration   = errors.New("duración mencionada pero no interpretable")
	ErrEmptyTranscript    = errors.New("transcripción vacía")
)

// Command es una orden de clip ya interpretada.
type Command struct {
	Duration time.Duration
	Raw      string
}

// isWakeToken acepta el nombre exacto y sus deformaciones frecuentes de ASR
// (con la voz entrecortada, p. ej. riéndose, «Ressy» llega como «rechi»):
// distancia <=2 a «ressy» o a «resi». La palabra aislada no clipea: sin
// intención de clip en el mismo enunciado no hay orden.
func isWakeToken(t string) bool {
	if wakeTokens[t] {
		return true
	}
	return levenshtein(t, "ressy") <= 2 || levenshtein(t, "resi") <= 2
}

var wakeTokens = map[string]bool{
	"ressy": true,
	"resy":  true, // variantes frecuentes de transcripción
	"resi":  true,
	"reci":  true,
}

var numberWords = map[string]int{
	"un": 1, "una": 1, "uno": 1, "dos": 2, "tres": 3, "cuatro": 4, "cinco": 5,
	"seis": 6, "siete": 7, "ocho": 8, "nueve": 9, "diez": 10,
	"once": 11, "doce": 12, "trece": 13, "catorce": 14, "quince": 15,
	"dieciseis": 16, "diecisiete": 17, "dieciocho": 18, "diecinueve": 19,
	"veinte": 20, "veintiuno": 21, "veintidos": 22, "veintitres": 23,
	"veinticuatro": 24, "veinticinco": 25, "veintiseis": 26, "veintisiete": 27,
	"veintiocho": 28, "veintinueve": 29,
	"treinta": 30, "cuarenta": 40, "cincuenta": 50,
	"sesenta": 60, "setenta": 70, "ochenta": 80, "noventa": 90,
	"cien": 100, "ciento": 100, "doscientos": 200, "trescientos": 300, "mil": 1000,
}

var foldReplacer = strings.NewReplacer(
	"á", "a", "é", "e", "í", "i", "ó", "o", "ú", "u", "ü", "u", "ñ", "n",
)

func normalize(text string) string {
	text = foldReplacer.Replace(strings.ToLower(text))
	var b strings.Builder
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsSpace(r) {
			b.WriteRune(r)
		} else {
			b.WriteRune(' ')
		}
	}
	return b.String()
}

// NormalizeTokens normaliza una transcripción (minúsculas, sin tildes ni
// puntuación, espacios colapsados) y la divide en tokens.
func NormalizeTokens(text string) []string {
	return strings.Fields(normalize(text))
}

// IsStrictWakeToken dice si token es «ressy» o una variante a distancia
// Damerau-Levenshtein <=2. La ruta rápida de voz la usa como confirmación
// textual estricta del nombre en el texto primario.
func IsStrictWakeToken(token string) bool {
	return damerauLevenshtein(token, "ressy") <= 2
}

func damerauLevenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	la, lb := len(ra), len(rb)
	d := make([][]int, la+1)
	for i := range d {
		d[i] = make([]int, lb+1)
		d[i][0] = i
	}
	for j := 0; j <= lb; j++ {
		d[0][j] = j
	}
	for i := 1; i <= la; i++ {
		for j := 1; j <= lb; j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			v := min3(d[i-1][j]+1, d[i][j-1]+1, d[i-1][j-1]+cost)
			if i > 1 && j > 1 && ra[i-1] == rb[j-2] && ra[i-2] == rb[j-1] {
				if t := d[i-2][j-2] + 1; t < v {
					v = t
				}
			}
			d[i][j] = v
		}
	}
	return d[la][lb]
}

func hasIntent(tokens []string) bool {
	for _, t := range tokens {
		if strings.Contains(t, "clip") {
			return true
		}
		// El ASR se come la consonante inicial de «clipe» con el ataque suave
		// («lipe», «plipe» en pruebas reales): con el nombre presente en el mismo
		// enunciado, una distancia de edición de 1 basta como intención.
		if levenshtein(t, "clipe") <= 1 || strings.HasSuffix(t, "ipe") || strings.HasSuffix(t, "ipea") {
			return true
		}
	}
	return false
}

func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur := make([]int, len(rb)+1)
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min3(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(rb)]
}

func min3(a, b, c int) int {
	m := a
	if b < m {
		m = b
	}
	if c < m {
		m = c
	}
	return m
}

var digitDuration = regexp.MustCompile(`(\d+)\s*(segundos|segundo|minutos|minuto|segs|mins)\b`)

func hasUnitToken(tokens []string) bool {
	for _, t := range tokens {
		switch t {
		case "segundos", "segundo", "segs", "minutos", "minuto", "mins":
			return true
		}
	}
	return false
}

// parseNumberPhrase suma tokens de número unidos por «y» (p. ej. «treinta y cinco»).
func parseNumberPhrase(tokens []string) (int, bool) {
	total, ok := 0, false
	for _, t := range tokens {
		if t == "y" {
			continue
		}
		if n, isNum := numberWords[t]; isNum {
			total += n
			ok = true
			continue
		}
		return 0, false
	}
	return total, ok
}

// durationFromTokens busca «<cantidad> segundos|minutos» en palabras o dígitos.
func durationFromTokens(tokens []string) (time.Duration, bool) {
	joined := strings.Join(tokens, " ")
	if strings.Contains(joined, "medio minuto") {
		return 30 * time.Second, true
	}
	if m := digitDuration.FindStringSubmatch(joined); m != nil {
		n, _ := strconv.Atoi(m[1])
		if strings.HasPrefix(m[2], "min") {
			return time.Duration(n) * time.Minute, true
		}
		return time.Duration(n) * time.Second, true
	}
	for i, t := range tokens {
		isMin := t == "minutos" || t == "minuto" || t == "mins"
		isSec := t == "segundos" || t == "segundo" || t == "segs"
		if !isMin && !isSec {
			continue
		}
		// La cantidad puede ocupar hasta 5 tokens anteriores («doscientos setenta y cinco»):
		// se prueba primero el ancho mayor para no quedarse con «cinco» a secas.
		for width := 5; width >= 1; width-- {
			if width > i {
				continue
			}
			if n, ok := parseNumberPhrase(tokens[i-width : i]); ok {
				if isMin {
					return time.Duration(n) * time.Minute, true
				}
				return time.Duration(n) * time.Second, true
			}
		}
	}
	return 0, false
}

// Parse interpreta una transcripción. def es la duración por defecto y max el tope.
func Parse(transcript string, def, max time.Duration) (Command, error) {
	if strings.TrimSpace(transcript) == "" {
		return Command{}, ErrEmptyTranscript
	}
	if def <= 0 {
		def = 30 * time.Second
	}
	tokens := NormalizeTokens(transcript)
	wake := false
	for _, t := range tokens {
		if isWakeToken(t) {
			wake = true
			break
		}
	}
	if !wake {
		return Command{}, ErrNoWake
	}
	if !hasIntent(tokens) {
		return Command{}, ErrNoIntent
	}
	dur := def
	if d, ok := durationFromTokens(tokens); ok {
		dur = d
	} else if hasUnitToken(tokens) {
		// Hay «segundos/minutos» pero ninguna cantidad interpretable: decirlo,
		// no aplicar la duración por defecto en silencio.
		return Command{}, ErrUnparsedDuration
	}
	if dur < time.Second || (max > 0 && dur > max) {
		return Command{}, ErrDurationOutOfRange
	}
	return Command{Duration: dur, Raw: transcript}, nil
}
