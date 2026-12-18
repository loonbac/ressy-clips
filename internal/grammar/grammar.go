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
	ErrNoWake              = errors.New("sin nombre de activación")
	ErrNoIntent            = errors.New("sin intención de clip")
	ErrDurationOutOfRange  = errors.New("duración fuera de rango")
	ErrEmptyTranscript     = errors.New("transcripción vacía")
)

// Command es una orden de clip ya interpretada.
type Command struct {
	Duration time.Duration
	Raw      string
}

var wakeTokens = map[string]bool{
	"ressy": true,
	"resy":  true, // variantes frecuentes de transcripción
	"resi":  true,
	"reci":  true,
}

var numberWords = map[string]int{
	"un": 1, "una": 1, "dos": 2, "tres": 3, "cuatro": 4, "cinco": 5,
	"seis": 6, "siete": 7, "ocho": 8, "nueve": 9, "diez": 10,
	"once": 11, "doce": 12, "trece": 13, "catorce": 14, "quince": 15,
	"dieciseis": 16, "diecisiete": 17, "dieciocho": 18, "diecinueve": 19,
	"veinte": 20, "treinta": 30, "cuarenta": 40, "cincuenta": 50,
	"sesenta": 60, "setenta": 70, "ochenta": 80, "noventa": 90,
	"cien": 100, "ciento": 100, "doscientos": 200, "trescientos": 300,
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

func hasIntent(tokens []string) bool {
	for _, t := range tokens {
		if strings.Contains(t, "clip") || strings.Contains(t, "clipea") {
			return true
		}
	}
	return false
}

var digitDuration = regexp.MustCompile(`(\d+)\s*(segundos|segundo|minutos|minuto|segs|mins)\b`)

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
		// La cantidad puede ocupar hasta 3 tokens anteriores («treinta y cinco»):
		// se prueba primero el ancho mayor para no quedase con «cinco» a secas.
		for width := 3; width >= 1 && width <= i; width-- {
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
	tokens := strings.Fields(normalize(transcript))
	wake := false
	for _, t := range tokens {
		if wakeTokens[t] {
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
	}
	if dur < time.Second || (max > 0 && dur > max) {
		return Command{}, ErrDurationOutOfRange
	}
	return Command{Duration: dur, Raw: transcript}, nil
}
