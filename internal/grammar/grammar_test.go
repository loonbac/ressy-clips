package grammar

import (
	"errors"
	"testing"
	"time"
)

func TestStrictWakeToken(t *testing.T) {
	cases := map[string]bool{
		"ressy": true,
		"resy":  true,
		"resi":  true,
		"reci":  false,
		"presi": false,
		"si":    false,
	}
	for token, want := range cases {
		if got := IsStrictWakeToken(token); got != want {
			t.Errorf("IsStrictWakeToken(%q) = %v, quiero %v", token, got, want)
		}
	}
}

func TestNormalizeTokens(t *testing.T) {
	got := NormalizeTokens("  ¡Ressy,  clipea ESTO! ")
	want := []string{"ressy", "clipea", "esto"}
	if len(got) != len(want) {
		t.Fatalf("NormalizeTokens = %q, quiero %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("NormalizeTokens = %q, quiero %q", got, want)
		}
	}
}

func TestParse(t *testing.T) {
	def := 30 * time.Second
	max := 5 * time.Minute
	cases := []struct {
		name    string
		in      string
		want    time.Duration
		wantErr error
	}{
		{"por defecto saca clip", "Ressy, saca un clip", 30 * time.Second, nil},
		{"por defecto clipea esto", "ressy clipea esto", 30 * time.Second, nil},
		{"segundos en dígitos", "Ressy clipea 40 segundos", 40 * time.Second, nil},
		{"un minuto", "ressy clipea un minuto", time.Minute, nil},
		{"palabras compuestas", "Ressy, clipea treinta y cinco segundos", 35 * time.Second, nil},
		{"medio minuto", "ressy saca un clip de medio minuto", 30 * time.Second, nil},
		{"dos minutos en palabras", "Resy clipea dos minutos", 2 * time.Minute, nil},
		{"veinticinco fusionado", "ressy clipea veinticinco segundos", 25 * time.Second, nil},
		{"doscientos setenta y cinco", "ressy clipea doscientos setenta y cinco segundos", 275 * time.Second, nil},
		{"unidad sin cantidad", "ressy clipea muchos segundos", 0, ErrUnparsedDuration},
		{"voz real: reci clipe a esto", "Reci, clipe a esto", 30 * time.Second, nil},
		{"voz real: reci saca un clipe", "Reci, saca un clipe", 30 * time.Second, nil},
		{"voz real: 40 segundos", "Reci, clipe a 40 segundos", 40 * time.Second, nil},
		{"voz real: 1 minuto", "Reci, clipe a 1 minuto", time.Minute, nil},
		{"e2e: lipe sin c inicial", "Reci, lipe a esto", 30 * time.Second, nil},
		{"e2e: plipe con p por c", "Resi, plipe a 40 segundos", 40 * time.Second, nil},
		{"e2e: lipea sin c inicial", "Resi, lipea esto", 30 * time.Second, nil},
		{"clima no es intento", "Ressy, el clima está bien", 0, ErrNoIntent},
		{"rechi deformado (risa)", "Rechi, clipea esto", 30 * time.Second, nil},
		{"gracias no es wake", "gracias, clipea esto", 0, ErrNoWake},
		{"sin wake", "saca un clip de 40 segundos", 0, ErrNoWake},
		{"sin intención", "Ressy, qué hora es", 0, ErrNoIntent},
		{"sobre el tope", "ressy clipea 10 minutos", 0, ErrDurationOutOfRange},
		{"vacía", "  ", 0, ErrEmptyTranscript},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Parse(c.in, def, max)
			if c.wantErr != nil {
				if !errors.Is(err, c.wantErr) {
					t.Fatalf("Parse(%q) err = %v, quiero %v", c.in, err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse(%q) error inesperado: %v", c.in, err)
			}
			if got.Duration != c.want {
				t.Fatalf("Parse(%q) = %v, quiero %v", c.in, got.Duration, c.want)
			}
		})
	}
}
