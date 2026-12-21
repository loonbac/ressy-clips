package voice

import (
	"context"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func constFrame(amp int16) []int16 {
	f := make([]int16, FrameSamples)
	for i := range f {
		f[i] = amp
	}
	return f
}

func TestSegmenterReturnsUtteranceAfterSilence(t *testing.T) {
	seg := NewSegmenter(DefaultSampleRate)
	for i := 0; i < 50; i++ {
		if _, ok := seg.Process(constFrame(0)); ok {
			t.Fatal("silencio no debe producir enunciado")
		}
	}
	for i := 0; i < 100; i++ {
		seg.Process(constFrame(8000))
	}
	var utt []int16
	for i := 0; i < 60; i++ {
		if u, ok := seg.Process(constFrame(0)); ok {
			utt = u
			break
		}
	}
	if len(utt) < DefaultSampleRate/2 {
		t.Fatalf("enunciado demasiado corto: %d samples", len(utt))
	}
}

func TestSegmenterAcceptsFastShortCommand(t *testing.T) {
	// Una orden real hablada rápido dura ~0,4 s de voz: no debe descartarse.
	seg := NewSegmenter(DefaultSampleRate)
	for i := 0; i < 20; i++ {
		seg.Process(constFrame(8000))
	}
	for i := 0; i < 60; i++ {
		if _, ok := seg.Process(constFrame(0)); ok {
			return
		}
	}
	t.Fatal("una orden corta de ~0,4 s debió aceptarse")
}

func TestSegmenterDetectsQuietSpeech(t *testing.T) {
	// Voz real de micrófono de escritorio: RMS ~0,01 (amp ~350), ambiente ~0,001 (amp ~20).
	seg := NewSegmenter(DefaultSampleRate)
	for i := 0; i < 50; i++ {
		seg.Process(constFrame(20))
	}
	for i := 0; i < 40; i++ {
		seg.Process(constFrame(350))
	}
	for i := 0; i < 60; i++ {
		if _, ok := seg.Process(constFrame(20)); ok {
			return
		}
	}
	t.Fatal("la voz baja realista no fue detectada")
}

func TestSegmenterPreservesSoftOnset(t *testing.T) {
	// El ataque suave (amp 120, bajo el umbral de disparo pero sobre el de silencio)
	// debe quedar dentro del enunciado: sin pre-roll se pierden las primeras sílabas.
	seg := NewSegmenter(DefaultSampleRate)
	for i := 0; i < 30; i++ {
		seg.Process(constFrame(20))
	}
	for i := 0; i < 10; i++ {
		seg.Process(constFrame(120))
	}
	for i := 0; i < 40; i++ {
		seg.Process(constFrame(8000))
	}
	var utt []int16
	for i := 0; i < 60; i++ {
		if u, ok := seg.Process(constFrame(20)); ok {
			utt = u
			break
		}
	}
	if len(utt) == 0 {
		t.Fatal("sin enunciado")
	}
	firstLoud := -1
	for i, s := range utt {
		if s == 8000 {
			firstLoud = i
			break
		}
	}
	if firstLoud <= 0 || utt[firstLoud-1] != 120 {
		t.Fatalf("el ataque suave se perdió: primer frame fuerte en %d", firstLoud)
	}
}

func TestSegmenterIgnoresShortBurst(t *testing.T) {
	seg := NewSegmenter(DefaultSampleRate)
	seg.Process(constFrame(12000))
	seg.Process(constFrame(12000))
	for i := 0; i < 60; i++ {
		if _, ok := seg.Process(constFrame(0)); ok {
			t.Fatal("un golpe corto no debe transcribirse")
		}
	}
}

type blockingTranscriber struct {
	entered chan struct{}
	release chan struct{}
}

func (b *blockingTranscriber) Transcribe(ctx context.Context, samples []int16, sampleRate int) (string, error) {
	b.entered <- struct{}{}
	<-b.release
	return "hola", nil
}
func TestRunDoesNotBlockOnTranscription(t *testing.T) {
	frames := make(chan []int16, 1000)
	tr := &blockingTranscriber{entered: make(chan struct{}, 4), release: make(chan struct{})}
	var mu sync.Mutex
	var ends []time.Time
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go Run(ctx, frames, tr, func(end time.Time, transcript string) { mu.Lock(); ends = append(ends, end); mu.Unlock() })
	rng := rand.New(rand.NewSource(7))
	frameN := 0
	noiseFrame := func() []int16 {
		frameN++
		return speechLikeFrame(rng, frameN%9 < 6)
	}
	sendUtterance := func() {
		for i := 0; i < 30; i++ {
			frames <- noiseFrame() // tipo voz: ZCR alto, no tonal
		}
		for i := 0; i < 60; i++ {
			frames <- constFrame(0)
		}
	}
	sendUtterance()
	select {
	case <-tr.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("la primera transcripción nunca empezó")
	}
	// Con la primera transcripción aún bloqueada, el segundo enunciado debe
	// segmentarse y llegar a transcribirse: Run no puede bloquearse.
	sendUtterance()
	var secondEnteredAt time.Time
	select {
	case <-tr.entered:
		secondEnteredAt = time.Now()
	case <-time.After(2 * time.Second):
		t.Fatal("Run se bloqueó en la transcripción: el segundo enunciado nunca empezó")
	}
	close(tr.release)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(ends)
		mu.Unlock()
		if n == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(ends) != 2 {
		t.Fatalf("enunciados entregados = %d, quiero 2", len(ends))
	}
	if ends[0].After(secondEnteredAt) {
		t.Fatalf("el fin del primer enunciado (%v) se tomó tras la segunda transcripción (%v)", ends[0], secondEnteredAt)
	}
}

func TestWhisperTranscriberWithFakeBinary(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "whisper-cli-fake")
	body := "#!/bin/sh\n" +
		"out=\"\"\n" +
		"prev=\"\"\n" +
		"for a in \"$@\"; do if [ \"$prev\" = \"-of\" ]; then out=\"$a\"; fi; prev=\"$a\"; done\n" +
		"printf 'Ressy, clipea esto\\n' > \"$out.txt\"\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	model := filepath.Join(dir, "modelo.bin")
	if err := os.WriteFile(model, []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}
	tr, err := NewWhisperTranscriber(script, model, "es", 5*time.Second)
	if err != nil {
		t.Fatalf("NewWhisperTranscriber: %v", err)
	}
	text, err := tr.Transcribe(context.Background(), constFrame(1000), DefaultSampleRate)
	if err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	if !strings.Contains(text, "Ressy") {
		t.Fatalf("texto inesperado: %q", text)
	}
}

func TestWhisperArgsIncludePrompt(t *testing.T) {
	tr := &WhisperTranscriber{Bin: "whisper-cli", Model: "m.bin", Lang: "es", Prompt: DefaultPrompt}
	args := strings.Join(tr.args("u.wav", "u", DefaultPrompt, "m.bin"), " ")
	if !strings.Contains(args, "--prompt Ressy") {
		t.Fatalf("args sin prompt de sesgo: %s", args)
	}
}

type orderTranscriber struct{ text string }

func (o orderTranscriber) Transcribe(ctx context.Context, s []int16, sr int) (string, error) {
	return o.text, nil
}
func (o orderTranscriber) TranscribeNeutral(ctx context.Context, s []int16, sr int) (string, error) {
	return o.text, nil
}
func (o orderTranscriber) TranscribeNoPrompt(ctx context.Context, s []int16, sr int) (string, error) {
	return o.text, nil
}

func sineFrame(freq float64, amp int16) []int16 {
	f := make([]int16, FrameSamples)
	for i := range f {
		f[i] = int16(float64(amp) * math.Sin(2*math.Pi*freq*float64(i)/float64(DefaultSampleRate)))
	}
	return f
}

func runOneUtterance(t *testing.T, tr Transcriber, makeFrame func() []int16) (bool, string) {
	t.Helper()
	frames := make(chan []int16, 1000)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan string, 1)
	go Run(ctx, frames, tr, func(end time.Time, text string) { got <- text })
	for i := 0; i < 40; i++ {
		frames <- makeFrame()
	}
	for i := 0; i < 60; i++ {
		frames <- constFrame(0)
	}
	select {
	case text := <-got:
		return true, text
	case <-time.After(2 * time.Second):
		return false, ""
	}
}

func TestRunRejectsTonalHumming(t *testing.T) {
	// Tarareo: tono senoidal sostenido. Aunque el transcriptor devolviera una
	// orden alucinada, el gate tonal lo descarta antes del ASR.
	called, _ := runOneUtterance(t, orderTranscriber{"Ressy, clipea un minuto"}, func() []int16 { return sineFrame(220, 12000) })
	if called {
		t.Fatal("el tarareo no debe llegar al handler")
	}
}

func TestRunAcceptsSpeechLikeAudio(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	n := 0
	makeFrame := func() []int16 {
		n++
		return speechLikeFrame(rng, n%9 < 6)
	}
	called, text := runOneUtterance(t, orderTranscriber{"Reci, clipe a esto"}, makeFrame)
	if !called || text != "Reci, clipe a esto" {
		t.Fatalf("audio tipo voz no aceptado: called=%v text=%q", called, text)
	}
}

type confirmFake struct{ primary, neutral, noPrompt string }

func (c confirmFake) Transcribe(ctx context.Context, s []int16, sr int) (string, error) {
	return c.primary, nil
}
func (c confirmFake) TranscribeNeutral(ctx context.Context, s []int16, sr int) (string, error) {
	return c.neutral, nil
}
func (c confirmFake) TranscribeNoPrompt(ctx context.Context, s []int16, sr int) (string, error) {
	return c.noPrompt, nil
}

func speechLikeFrames(t *testing.T) func() []int16 {
	t.Helper()
	rng := rand.New(rand.NewSource(42))
	n := 0
	return func() []int16 {
		n++
		return speechLikeFrame(rng, n%9 < 6)
	}
}

func TestRunRejectsUnconfirmedHallucination(t *testing.T) {
	called, _ := runOneUtterance(t, confirmFake{primary: "Ressy, el clip está bien buena", neutral: "(música)", noPrompt: "(música)"}, speechLikeFrames(t))
	if called {
		t.Fatal("la alucinación sin confirmación no debe llegar al handler")
	}
}

func TestRunRejectsWhenOnlyOneVerifierConfirms(t *testing.T) {
	// La pasada neutra garblea («Recicle peso») y la sin prompt sí oye la orden:
	// sin orden estricta en el primario una sola confirmación no basta.
	called, _ := runOneUtterance(t, confirmFake{primary: "Ressy, el clip está bien buena", neutral: "Recicle peso", noPrompt: "Resi, el clip está bien buena"}, speechLikeFrames(t))
	if called {
		t.Fatal("una sola confirmación no debe bastar sin orden estricta")
	}
}

func TestRunRejectsHallucinationWithZeroVerifiers(t *testing.T) {
	// Aunque la distancia de wake caiga en zona gris, el wake no acepta por sí
	// solo: sin orden estricta y con ambas pasadas sin sesgo garbleadas, la
	// alucinación se rechaza.
	called, _ := runOneUtterance(t, confirmFake{primary: "Ressy, el clip está bien buena", neutral: "(música)", noPrompt: "(ruido)"}, speechLikeFrames(t))
	if called {
		t.Fatal("una alucinación sin verificadores no debe llegar al handler")
	}
}

type countingConfirmTranscriber struct {
	mu            sync.Mutex
	primary       string
	neutral       string
	noPrompt      string
	neutralCalls  int
	noPromptCalls int
	gate          chan struct{} // si no es nil, los verificadores bloquean hasta cerrarlo
}

func (c *countingConfirmTranscriber) Transcribe(ctx context.Context, s []int16, sr int) (string, error) {
	return c.primary, nil
}
func (c *countingConfirmTranscriber) TranscribeNeutral(ctx context.Context, s []int16, sr int) (string, error) {
	c.mu.Lock()
	c.neutralCalls++
	c.mu.Unlock()
	if c.gate != nil {
		<-c.gate
	}
	if c.neutral != "" {
		return c.neutral, nil
	}
	return "(música)", nil
}
func (c *countingConfirmTranscriber) TranscribeNoPrompt(ctx context.Context, s []int16, sr int) (string, error) {
	c.mu.Lock()
	c.noPromptCalls++
	c.mu.Unlock()
	if c.gate != nil {
		<-c.gate
	}
	if c.noPrompt != "" {
		return c.noPrompt, nil
	}
	return "(ruido)", nil
}

func TestRunFastPathAcceptsWithClipVerbInUnbiasedPass(t *testing.T) {
	// La vía rápida transcribe de forma síncrona la pasada neutra y acepta si
	// conserva un verbo de clip. Con verbo en la neutra, la segunda pasada no
	// se corre: el usuario espera un solo ASR (~5,6 s) en vez de dos (~11 s).
	ct := &countingConfirmTranscriber{
		primary:  "Ressy, clipea esto.",
		neutral:  "Recyclipea esto.",
		noPrompt: "Recyclepea esto.",
	}
	called, text := runOneUtterance(t, ct, speechLikeFrames(t))
	if !called || text != "Ressy, clipea esto." {
		t.Fatalf("la ruta rápida con verbo de clip sin sesgo debía aceptar: called=%v text=%q", called, text)
	}
	ct.mu.Lock()
	n, np := ct.neutralCalls, ct.noPromptCalls
	ct.mu.Unlock()
	if n != 1 || np != 0 {
		t.Fatalf("con verbo en la neutra la vía rápida no debe pagar la segunda pasada: neutral=%d noPrompt=%d", n, np)
	}
}

// Si la pasada neutra no trae verbo, la segunda (sin prompt) sí se corre y
// puede confirmar la orden: el corto-circuito no debe perder ese caso.
func TestRunFastPathFallsBackToNoPromptWhenNeutralLacksVerb(t *testing.T) {
	ct := &countingConfirmTranscriber{
		primary:  "Ressy, clipea esto.",
		neutral:  "(música)",
		noPrompt: "Recyclipea esto.",
	}
	called, text := runOneUtterance(t, ct, speechLikeFrames(t))
	if !called || text != "Ressy, clipea esto." {
		t.Fatalf("la segunda pasada con verbo debe confirmar: called=%v text=%q", called, text)
	}
	ct.mu.Lock()
	n, np := ct.neutralCalls, ct.noPromptCalls
	ct.mu.Unlock()
	if n != 1 || np != 1 {
		t.Fatalf("sin verbo en la neutra debe correr la segunda pasada: neutral=%d noPrompt=%d", n, np)
	}
}

func TestRunFastPathRejectsWhenUnbiasedPassesLackClipVerb(t *testing.T) {
	// Los dos FP reales medidos tienen orden estricta en el primario pero
	// ninguna pasada sin sesgo con verbo de clip: la vía rápida debe rechazar
	// y no invocar onUtterance.
	for _, tc := range []struct {
		name              string
		neutral, noPrompt string
	}{
		{"FP 095455.961", "Lo de la nada van a decir que ya no tiene...", "de la nada van a decir que ya no tiene"},
		{"FP 100101.347", "No, no, no, no.", "No, no, no, no."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ct := &countingConfirmTranscriber{
				primary:  "Ressy, clipea un minuto.",
				neutral:  tc.neutral,
				noPrompt: tc.noPrompt,
			}
			called, _ := runOneUtterance(t, ct, speechLikeFrames(t))
			if called {
				t.Fatal("la vía rápida sin verbo de clip en pasadas sin sesgo no debe invocar onUtterance")
			}
			ct.mu.Lock()
			n, np := ct.neutralCalls, ct.noPromptCalls
			ct.mu.Unlock()
			if n != 1 || np != 1 {
				t.Fatalf("la vía rápida debe transcribir una vez cada pasada antes de rechazar: neutral=%d noPrompt=%d", n, np)
			}
		})
	}
}

func TestRunInvokesVerifiersWhenFastPathFailsAndAuditAccepts(t *testing.T) {
	// Sin ruta rápida (la orden no es estricta: falta nombre de wake y no es
	// "saca") se invocan ambos verificadores; la auditoría acepta si ambos
	// parsean con la misma duración que el primario.
	ct := &countingConfirmTranscriber{
		primary:  "Reci, clipe a esto",
		neutral:  "Resi, clipe a esto",
		noPrompt: "Reci, clipe a esto",
	}
	called, text := runOneUtterance(t, ct, speechLikeFrames(t))
	if !called || text != "Reci, clipe a esto" {
		t.Fatalf("la auditoría debía aceptar: called=%v text=%q", called, text)
	}
	ct.mu.Lock()
	n, np := ct.neutralCalls, ct.noPromptCalls
	ct.mu.Unlock()
	if n != 1 || np != 1 {
		t.Fatalf("la ruta de auditoría debe invocar ambos verificadores: neutral=%d noPrompt=%d", n, np)
	}
}

func TestWhisperTranscriberDisabledWithoutModel(t *testing.T) {
	if _, err := NewWhisperTranscriber("whisper-cli", "", "es", time.Second); err == nil {
		t.Fatal("sin modelo debe fallar al construir")
	}
}

func TestWriteWAVHeader(t *testing.T) {
	wav := writeWAV([]int16{1, -1, 100}, 16000)
	if len(wav) != 44+6 || string(wav[:4]) != "RIFF" || string(wav[8:12]) != "WAVE" {
		t.Fatalf("WAV mal formado: %d bytes", len(wav))
	}
}

func TestConfirmOrder_RejectsFastPathWithZeroVerifiersShowingNoClipVerb(t *testing.T) {
	// La vía rápida ahora exige verbo de clip en la pasada neutra o sin prompt.
	// «(música)» y «(ruido)» no contienen verbo reconocible, así que rechaza
	// aunque el primario sea una orden estricta y el valle acústico bueno.
	got := confirmOrder("Ressy, clipea 15 segundos", "(música)", "(ruido)", 18.6, true, 300, 22.0, 4, 30*time.Second, 5*time.Minute)
	if got != "" {
		t.Fatalf("vía rápida sin verbo en pasadas sin sesgo no debe confirmar, got %q", got)
	}
}

func TestConfirmOrder_AcceptsFastPathWithClipVerbInNeutralPass(t *testing.T) {
	// El positivo real medido: la pasada neutra conserva el verbo fusionado
	// con el nombre («Recyclipea») y la vía rápida confirma.
	got := confirmOrder("Ressy, clipea esto.", "Recyclipea esto.", "Recyclepea esto.", 23.6, true, 800, 25.2, 5, 30*time.Second, 5*time.Minute)
	if got != "Ressy, clipea esto." {
		t.Fatalf("positivo real con verbo neutro debe confirmar, got %q", got)
	}
}

func TestConfirmOrder_RejectsMeasuredFalsePositives(t *testing.T) {
	// Los dos FP reales medidos: el prompt sesgado alucina «Ressy, clipea un
	// minuto.» pero las pasadas neutra y sin prompt no tienen verbo de clip.
	cases := []struct {
		name              string
		neutral, noPrompt string
		dist, plateau     float64
		width28           int
	}{
		{"FP 095455.961", "Lo de la nada van a decir que ya no tiene...", "de la nada van a decir que ya no tiene", 22.2, 25.0, 5},
		{"FP 100101.347", "No, no, no, no.", "No, no, no, no.", 20.2, 22.4, 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := confirmOrder("Ressy, clipea un minuto.", tc.neutral, tc.noPrompt, tc.dist, true, 850, tc.plateau, tc.width28, 30*time.Second, 5*time.Minute)
			if got != "" {
				t.Fatalf("FP medido debe rechazarse, got %q", got)
			}
		})
	}
}

func TestHasClipVerbInUnbiasedText(t *testing.T) {
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"orden real: Un resí. Clipe a 40 segundos.", "Un resí. Clipe a 40 segundos.", true},
		{"orden real: Resid, lipea esto.", "Resid, lipea esto.", true},
		{"orden real: Reci, clipe a esta.", "Reci, clipe a esta.", true},
		{"orden real: Clipe a un minuto. (noprompt)", "Clipe a un minuto.", true},
		{"orden real: SACONCLIP (noprompt)", "SACONCLIP", true},
		{"positivo real: Recyclipea esto.", "Recyclipea esto.", true},
		{"sin verbo: No, no, no, no.", "No, no, no, no.", false},
		{"sin verbo: Lo de la nada van a decir que ya no tiene...", "Lo de la nada van a decir que ya no tiene...", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasClipVerbInUnbiasedText(tc.text); got != tc.want {
				t.Fatalf("hasClipVerbInUnbiasedText(%q) = %v, quiero %v", tc.text, got, tc.want)
			}
		})
	}
}

func TestConfirmOrder_RejectsWakeFastPathWithLateOffsetAndZeroVerifiers(t *testing.T) {
	got := confirmOrder("Ressy, clipea 15 segundos", "(música)", "(ruido)", 18.6, true, 3500, 22.0, 4, 30*time.Second, 5*time.Minute)
	if got != "" {
		t.Fatalf("wake tardío sin verificadores no debe confirmar: %q", got)
	}
}

func TestConfirmOrder_AcceptsWakeLateOffsetWithBothVerifiersSameDuration(t *testing.T) {
	got := confirmOrder("Ressy, clipea 15 segundos", "Resi, clipea 15 segundos", "Reci, clipea 15 segundos", 18.6, true, 3500, 22.0, 4, 30*time.Second, 5*time.Minute)
	if got != "Ressy, clipea 15 segundos" {
		t.Fatalf("ruta de auditoría con ambos verificadores debe confirmar, got %q", got)
	}
}

func TestConfirmOrder_RejectsAuditPathWithDifferentDuration(t *testing.T) {
	// Fuera de la ruta rápida (offset tardío), un verificador con otra duración
	// no confirma la ruta de auditoría.
	got := confirmOrder("Ressy, clipea 15 segundos", "Resi, clipea 30 segundos", "(música)", 18.6, true, 3500, 22.0, 4, 30*time.Second, 5*time.Minute)
	if got != "" {
		t.Fatalf("duración distinta no debe confirmar: %q", got)
	}
}

func TestConfirmOrder_AcceptsWakeGrayWithBothVerifiersSameDuration(t *testing.T) {
	got := confirmOrder("Ressy, clipea 15 segundos", "Resi, clipea 15 segundos", "Reci, clipea 15 segundos", 24.0, true, 3500, 22.0, 4, 30*time.Second, 5*time.Minute)
	if got != "Ressy, clipea 15 segundos" {
		t.Fatalf("zona gris con ambos verificadores debe confirmar, got %q", got)
	}
}

func TestConfirmOrder_AcceptsNoWakeWithBothVerifiersSameDuration(t *testing.T) {
	got := confirmOrder("Ressy, clipea 15 segundos", "Resi, clipea 15 segundos", "Reci, clipea 15 segundos", 21.5, false, 0, 22.0, 4, 30*time.Second, 5*time.Minute)
	if got != "Ressy, clipea 15 segundos" {
		t.Fatalf("esperaba confirmación, got %q", got)
	}
}

func TestConfirmOrder_RejectsNoWakeWithOneVerifier(t *testing.T) {
	got := confirmOrder("Ressy, el clip está bien buena", "Recicle peso", "Resi, el clip está bien buena", 21.5, false, 0, 22.0, 4, 30*time.Second, 5*time.Minute)
	if got != "" {
		t.Fatalf("una sola confirmación no basta: %q", got)
	}
}

func TestConfirmOrder_AcceptsHighDistWhenBothUnbiasedConfirm(t *testing.T) {
	// S3: sin veto duro de DTW, una orden confirmada por ambas pasadas sin
	// sesgo con la misma duración se acepta aunque DTW no despertara o la
	// distancia sea alta.
	got := confirmOrder("Ressy, clipea 15 segundos", "Resi, clipea 15 segundos", "Reci, clipea 15 segundos", 40.0, false, 0, 22.0, 4, 30*time.Second, 5*time.Minute)
	if got != "Ressy, clipea 15 segundos" {
		t.Fatalf("distancia alta con ambas pasadas sin sesgo debe confirmar, got %q", got)
	}
}

func TestConfirmOrder_RejectsHighDistWithoutUnbiasedConfirmation(t *testing.T) {
	// S3: el rechazo de alucinaciones se mantiene cuando la verificación sin
	// sesgo no confirma la orden, aunque el primario parezca una orden.
	got := confirmOrder("Ressy, clipea un minuto.", "(música)", "(ruido)", 40.0, false, 0, 22.0, 4, 30*time.Second, 5*time.Minute)
	if got != "" {
		t.Fatalf("alucinación sin confirmación sin sesgo debe rechazarse, got %q", got)
	}
}

func TestConfirmOrder_RejectsGarbledVerifier(t *testing.T) {
	got := confirmOrder("Ressy, el clip está bien buena", "(música)", "(ruido)", 21.5, false, 0, 22.0, 4, 30*time.Second, 5*time.Minute)
	if got != "" {
		t.Fatalf("verificador garbled no debe confirmar: %q", got)
	}
}

func TestConfirmOrder_V4Matrix(t *testing.T) {
	cases := []struct {
		name                       string
		primary, neutral, noPrompt string
		wakeDist                   float64
		wake                       bool
		wakeOffsetMs               int
		plateauMean                float64
		width28                    int
		want                       string
	}{
		// Vía rápida con «(música)»/«(ruido)»: antes aceptaba solo con el
		// primario estricto; con el gate de texto sin sesgo esos verificadores
		// no tienen verbo de clip y la vía rápida ya no debe aceptar.
		{"strict fast path zero verifiers without unbiased clip verb rejects", "Resy, saca un clip.", "(música)", "(ruido)", 24.7, false, 1150, 24.0, 4, ""},
		{"strict fast path zero verifiers without unbiased clip verb rejects dist26.8", "Ressy, clipea.", "(música)", "(ruido)", 26.8, false, 850, 25.0, 3, ""},
		{"clip noun false positive shaped candidate", "La firma sí, el clip está bien buena", "(música)", "(ruido)", 24.5, false, 950, 24.0, 4, ""},
		{"late offset strict zero verifiers", "Resy, saca un clip.", "(música)", "(ruido)", 18.6, false, 3500, 22.0, 4, ""},
		{"deep offset strict zero verifiers", "Resy, saca un clip.", "(música)", "(ruido)", 21.7, false, 1850, 22.0, 4, ""},
		{"audit both verifiers same duration dist25 offset3500", "Resy, saca un clip.", "Resi, saca un clip.", "Reci, saca un clip.", 25.0, false, 3500, 22.0, 4, "Resy, saca un clip."},
		{"audit one verifier rejects", "Resy, saca un clip.", "Recicle peso", "Reci, saca un clip.", 25.0, false, 3500, 22.0, 4, ""},
		{"distance 28 rejects even with wake and strict text", "Resy, saca un clip.", "(música)", "(ruido)", 28.0, true, 300, 22.0, 4, ""},
		// Nuevo gate de valle: texto rápido válido pero valle angosto => no ruta rápida.
		{"fast text but narrow width28 rejects to audit", "Resy, saca un clip.", "(música)", "(ruido)", 24.1, false, 900, 24.0, 1, ""},
		{"fast text but high plateau rejects to audit", "Resy, saca un clip.", "(música)", "(ruido)", 24.1, false, 900, 31.0, 4, ""},
		// El valle sostenido ya no basta si las pasadas sin sesgo son
		// «(música)»/«(ruido)» (sin verbo de clip): el gate de texto sin sesgo
		// también es obligatorio en la vía rápida.
		{"fast text with sustained valley rejects without unbiased clip verb", "Resy, saca un clip.", "(música)", "(ruido)", 24.1, false, 900, 24.0, 3, ""},
		// FP real reportado: texto con habla de TV arrastrada => pureza lo rechaza.
		{"real FP trailing TV speech rejected by purity", "Ressy, clipea un minuto de lovi.", "(música)", "(ruido)", 24.1, false, 900, 24.0, 4, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := confirmOrder(tc.primary, tc.neutral, tc.noPrompt, tc.wakeDist, tc.wake, tc.wakeOffsetMs, tc.plateauMean, tc.width28, 30*time.Second, 5*time.Minute)
			if got != tc.want {
				t.Fatalf("confirmOrder = %q, quiero %q", got, tc.want)
			}
		})
	}
}

func TestStrictCommand(t *testing.T) {
	cases := map[string]bool{
		"Ressy, clipea esto.":     true,
		"Resy, saca un clip.":     true,
		"saca un clip":            true,
		"el clip está bien buena": false,
		"clipea esto":             false,
		"Presi, lipea esto":       false,
		"RESSY, ¡CLIPEA ESTO!":    true,
		"¡Resy! Saca un clip.":    true,
	}
	for text, want := range cases {
		if got := strictCommand(text); got != want {
			t.Errorf("strictCommand(%q) = %v, quiero %v", text, got, want)
		}
	}
}

func TestCollapseRepeatedSentences(t *testing.T) {
	cases := []struct {
		name string
		text string
		want string
	}{
		{"triple a single", "Ressy, clipea. Ressy, clipea. Ressy, clipea.", "Ressy, clipea."},
		{"double keeps trailing period", "Ressy, clipea un minuto. Ressy, clipea un minuto.", "Ressy, clipea un minuto."},
		{"A B A preserved", "Ressy, clipea. otra cosa. Ressy, clipea.", "Ressy, clipea. otra cosa. Ressy, clipea."},
		{"no period text unchanged", "Ressy, clipea esto", "Ressy, clipea esto"},
		{"no period duplicate collapses", "Ressy, clipea. Ressy, clipea", "Ressy, clipea"},
		{"normal text unchanged", "Ressy, clipea quince segundos.", "Ressy, clipea quince segundos."},
	}
	for _, tc := range cases {
		if got := collapseRepeatedSentences(tc.text); got != tc.want {
			t.Errorf("%s: collapseRepeatedSentences(%q) = %q, quiero %q", tc.name, tc.text, got, tc.want)
		}
	}
}

type countingTranscriber struct{ calls int }

func (c *countingTranscriber) Transcribe(ctx context.Context, s []int16, sr int) (string, error) {
	c.calls++
	return "Resi, clipea esto", nil
}

func TestCandidateDumpFilename(t *testing.T) {
	ts := time.Date(2026, 12, 19, 8, 4, 5, 12000000, time.UTC)
	cases := []struct {
		name    string
		outcome string
		dist    float64
		offset  int
		want    string
	}{
		{"accept dist<10 offset 0", "accept", 8.4, 0, "20261219-080405.012_accept_d8.4_o0ms.wav"},
		{"reject dist 24.1", "reject", 24.1, 900, "20261219-080405.012_reject_d24.1_o900ms.wav"},
		{"filter_unvoiced preserved", "filter_unvoiced", 17.9, 750, "20261219-080405.012_filter_unvoiced_d17.9_o750ms.wav"},
		{"filter_tonal preserved", "filter_tonal", 20.9, 350, "20261219-080405.012_filter_tonal_d20.9_o350ms.wav"},
		{"filter_impulsive preserved", "filter_impulsive", 19.2, 400, "20261219-080405.012_filter_impulsive_d19.2_o400ms.wav"},
		{"unknown outcome sanitized", "raro", 30.0, 1500, "20261219-080405.012_reject_d30.0_o1500ms.wav"},
	}
	for _, tc := range cases {
		got := candidateDumpFilename(ts, tc.outcome, tc.dist, tc.offset)
		if got != tc.want {
			t.Errorf("%s: got %q, quiero %q", tc.name, got, tc.want)
		}
	}
}

func TestCandidateDumpEnabledGate(t *testing.T) {
	t.Setenv("RESSY_DUMP_CANDIDATES", "")
	if candidateDumpEnabled() {
		t.Fatal("vacío debe estar deshabilitado")
	}
	t.Setenv("RESSY_DUMP_CANDIDATES", "1")
	if !candidateDumpEnabled() {
		t.Fatal("no vacío debe habilitar")
	}
}

func TestPlanCandidateDumpRotation(t *testing.T) {
	base := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	makeFiles := func(n int) []candidateDumpFile {
		files := make([]candidateDumpFile, 0, n)
		for i := 0; i < n; i++ {
			files = append(files, candidateDumpFile{
				name:    "f" + string(rune('a'+i)) + ".wav",
				modTime: base.Add(time.Duration(i) * time.Second),
			})
		}
		return files
	}
	if got := planCandidateDumpRotation(makeFiles(5), 5); len(got) != 0 {
		t.Fatalf("en el cupo no debe borrar nada: %v", got)
	}
	got := planCandidateDumpRotation(makeFiles(5), 3)
	if len(got) != 2 || got[0] != "fa.wav" || got[1] != "fb.wav" {
		t.Fatalf("debe borrar los 2 más viejos, got %v", got)
	}
}

func TestRotateCandidateDumpsTempDir(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	for i := 0; i < 105; i++ {
		p := filepath.Join(dir, candidateDumpFilename(base.Add(time.Duration(i)*time.Second), "accept", 10.0, i))
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		mt := base.Add(time.Duration(i) * time.Second)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "nota.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := rotateCandidateDumps(dir, candidateDumpMaxFiles); err != nil {
		t.Fatalf("rotateCandidateDumps: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	wavs := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".wav") {
			wavs++
		}
	}
	if wavs != candidateDumpMaxFiles {
		t.Fatalf("quedan %d wavs, quiero %d", wavs, candidateDumpMaxFiles)
	}
	if _, err := os.Stat(filepath.Join(dir, "nota.txt")); err != nil {
		t.Fatalf("archivo no-wav no debe tocarse: %v", err)
	}
}

func TestDumpCandidateAudioWritesWAV(t *testing.T) {
	dir := t.TempDir()
	name := candidateDumpFilename(time.Now(), "accept", 12.3, 450)
	if err := dumpCandidateAudio(dir, []int16{1, -1, 100}, DefaultSampleRate, name); err != nil {
		t.Fatalf("dumpCandidateAudio: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != 44+6 || string(data[:4]) != "RIFF" {
		t.Fatalf("WAV mal formado: %d bytes", len(data))
	}
}

func TestRunAlwaysAppliesAcousticFiltersEvenWithWake(t *testing.T) {
	// S3: un falso positivo de wake no debe saltarse los filtros acústicos:
	// un tarareo tonal se descarta antes del ASR aunque wake=true.
	wakeCalled := make(chan struct{}, 1)
	wakeStub := func(samples []int16) (int, float64, bool, float64, int) {
		select {
		case wakeCalled <- struct{}{}:
		default:
		}
		return 0, 10.0, true, 20.0, 5
	}
	tr := &countingTranscriber{}
	frames := make(chan []int16, 1000)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go runWithWake(ctx, frames, tr, wakeStub, func(end time.Time, text string) {})
	for i := 0; i < 40; i++ {
		frames <- sineFrame(220, 12000)
	}
	for i := 0; i < 60; i++ {
		frames <- constFrame(0)
	}
	select {
	case <-wakeCalled:
	case <-time.After(2 * time.Second):
		t.Fatal("el enunciado tonal nunca llegó a evaluarse")
	}
	time.Sleep(300 * time.Millisecond)
	if tr.calls != 0 {
		t.Fatalf("el tarareo con wake=true no debe llegar al ASR: calls=%d", tr.calls)
	}
}

func TestRunDumpsAcceptedUtteranceWAVWhenOptedIn(t *testing.T) {
	// Sin opt-in no se escribe audio del micrófono a disco.
	cacheNoOpt := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheNoOpt)
	t.Setenv("RESSY_DUMP_CANDIDATES", "")
	t.Setenv("RESSY_DUMP_ACCEPTED", "")
	ct := confirmFake{primary: "Ressy, clipea esto.", neutral: "Recyclipea esto.", noPrompt: "Recyclepea esto."}
	if called, _ := runOneUtterance(t, ct, speechLikeFrames(t)); !called {
		t.Fatal("el enunciado debía aceptarse")
	}
	if entries, err := os.ReadDir(filepath.Join(cacheNoOpt, "ressy-clips", "candidates")); err == nil && len(entries) > 0 {
		t.Fatalf("sin opt-in no debe escribir WAVs: %v", entries)
	}
	// Con RESSY_DUMP_ACCEPTED=1 se guarda el WAV aceptado con etiqueta accept.
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("RESSY_DUMP_ACCEPTED", "1")
	if called, _ := runOneUtterance(t, ct, speechLikeFrames(t)); !called {
		t.Fatal("el enunciado debía aceptarse")
	}
	dir := filepath.Join(cache, "ressy-clips", "candidates")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		entries, err := os.ReadDir(dir)
		if err == nil {
			for _, e := range entries {
				if strings.Contains(e.Name(), "_accept_") && strings.HasSuffix(e.Name(), ".wav") {
					return
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	entries, _ := os.ReadDir(dir)
	t.Fatalf("no se guardó WAV accept en %s: %v", dir, entries)
}

func TestRunSkipsASRForLongUtteranceWithoutWake(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	n := 0
	longSpeech := func() []int16 {
		n++
		return speechLikeFrame(rng, n%9 < 6)
	}
	ct := &countingTranscriber{}
	frames := make(chan []int16, 1000)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go Run(ctx, frames, ct, func(end time.Time, text string) {})
	for i := 0; i < 260; i++ { // ~5,2 s de pseudo-voz sin wake real
		frames <- longSpeech()
	}
	for i := 0; i < 60; i++ {
		frames <- constFrame(0)
	}
	time.Sleep(1500 * time.Millisecond)
	if ct.calls != 0 {
		t.Fatalf("el ASR se invocó %d veces para un enunciado largo sin wake", ct.calls)
	}
}

// Las cuatro órdenes reales de 13:12-13:13 (transcripción del enunciado
// completo, sin recorte): el gate debe aceptarlas. Con el recorte desde el
// offset del DTW whisper alucinaba «¡Suscríbete!»/«¡Esto!» y se perdían.
func TestRealOrdersFullTextAccepted(t *testing.T) {
	cases := []struct {
		name, primary, neutral, noprompt string
		dist, plateau                    float64
		offMs, w28                       int
	}{
		{"131227", "Ressy, clipea 15 segundos.", "Recyclipé a 15 segundos.", "Recyclipé a 15 segundos.", 23.9, 26.3, 1300, 4},
		{"131250", "Ressy, clipea quince segundos.", "Recyclipé a 15 segundos.", "Recyclipé a 15 segundos.", 24.2, 26.7, 1350, 3},
		{"131307", "Ressy, clipea esto.", "Prociclipé esto.", "Prociclipé esto.", 23.2, 25.0, 700, 5},
		{"131326", "Ressy, saca un clip de esto.", "Reciza el clip de esto.", "Reciza el clip de esto.", 20.4, 22.7, 1000, 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !fastAccept(tc.primary, tc.neutral, tc.noprompt, tc.dist, tc.offMs, tc.plateau, tc.w28) {
				t.Errorf("fastAccept debe aceptar la orden real con texto completo (%q)", tc.primary)
			}
		})
	}
}

// La pasada sin sesgo que decide el gate debe recibir el enunciado COMPLETO:
// recortar desde wakeOffset parte la frase cuando el offset es un falso mínimo
// del DTW (medido 2026-12-19 13:12-13:13: «Resy, clipea esto.» llegaba como
// «¡Esto!»).
func TestUnbiasedPassGetsFullUtterance(t *testing.T) {
	tr := &lengthRecordingTranscriber{}
	called, _ := runOneUtterance(t, tr, speechLikeFrames(t))
	_ = called
	if tr.neutralLen == 0 {
		t.Fatal("la pasada neutra no se llamó")
	}
	if tr.primaryLen != tr.neutralLen {
		t.Fatalf("la pasada sin sesgo debe recibir el enunciado completo: primario=%d muestras neutral=%d", tr.primaryLen, tr.neutralLen)
	}
}

type lengthRecordingTranscriber struct {
	primaryLen  int
	neutralLen  int
	noPromptLen int
}

func (l *lengthRecordingTranscriber) Transcribe(ctx context.Context, s []int16, sr int) (string, error) {
	l.primaryLen = len(s)
	return "Resy, clipea esto.", nil
}
func (l *lengthRecordingTranscriber) TranscribeNeutral(ctx context.Context, s []int16, sr int) (string, error) {
	l.neutralLen = len(s)
	return "Recyclipea esto.", nil
}
func (l *lengthRecordingTranscriber) TranscribeNoPrompt(ctx context.Context, s []int16, sr int) (string, error) {
	l.noPromptLen = len(s)
	return "Recyclepea esto.", nil
}

type shortCircuitTranscriber struct {
	neutralCalls  atomic.Int32
	noPromptCalls atomic.Int32
	neutralText   string
}

func (s *shortCircuitTranscriber) Transcribe(ctx context.Context, _ []int16, _ int) (string, error) {
	return "Ressy, clipea 20 segundos.", nil
}
func (s *shortCircuitTranscriber) TranscribeNeutral(ctx context.Context, _ []int16, _ int) (string, error) {
	s.neutralCalls.Add(1)
	return s.neutralText, nil
}
func (s *shortCircuitTranscriber) TranscribeNoPrompt(ctx context.Context, _ []int16, _ int) (string, error) {
	s.noPromptCalls.Add(1)
	return "Ressy, clipea 20 segundos.", nil
}

func TestRunAuditPathShortCircuitsNoPromptWhenNeutralRejects(t *testing.T) {
	tr := &shortCircuitTranscriber{neutralText: "hola que tal"}
	frames := make(chan []int16, 512)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	noWake := func([]int16) (int, float64, bool, float64, int) { return 0, 35.0, false, 35.0, 0 }
	go func() {
		defer close(done)
		runWithWake(ctx, frames, tr, noWake, func(time.Time, string) {})
	}()
	nextFrame := speechLikeFrames(t)
	for i := 0; i < 60; i++ {
		frames <- nextFrame()
	}
	for i := 0; i < 60; i++ {
		frames <- constFrame(0)
	}
	time.Sleep(400 * time.Millisecond)
	cancel()
	<-done
	if got := tr.neutralCalls.Load(); got != 1 {
		t.Fatalf("neutralCalls = %d, quiero 1", got)
	}
	if got := tr.noPromptCalls.Load(); got != 0 {
		t.Fatalf("noPromptCalls = %d, quiero 0 (debe cortocircuitar si neutral no coincide)", got)
	}
}

func TestRunDumpsWakeFilteredAudioWhenOptedIn(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("RESSY_DUMP_CANDIDATES", "1")
	t.Setenv("RESSY_DUMP_ACCEPTED", "")

	wakeStub := func([]int16) (int, float64, bool, float64, int) {
		return 12000, 17.9, true, 21.5, 6
	}
	tr := &countingTranscriber{}
	frames := make(chan []int16, 512)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		runWithWake(ctx, frames, tr, wakeStub, func(time.Time, string) {})
	}()
	// Ruido aperiódico (carraspera) con wake=true: descartado por hasVoicedStructure,
	// pero guardado como filter_unvoiced para clasificación y entrenamiento.
	rng := rand.New(rand.NewSource(7))
	for i := 0; i < 40; i++ {
		frames <- speechLikeFrame(rng, false)
	}
	for i := 0; i < 60; i++ {
		frames <- constFrame(0)
	}
	time.Sleep(350 * time.Millisecond)
	cancel()
	<-done

	if tr.calls != 0 {
		t.Fatalf("ruido aperiódico no debe llegar al ASR: calls=%d", tr.calls)
	}
	entries, err := os.ReadDir(filepath.Join(cache, "ressy-clips", "candidates"))
	if err != nil {
		t.Fatalf("ReadDir candidates: %v", err)
	}
	found := false
	for _, e := range entries {
		if strings.Contains(e.Name(), "_filter_unvoiced_d17.9_o750ms.wav") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("esperaba WAV con etiqueta _filter_unvoiced_d17.9_o750ms.wav, tengo: %v", entries)
	}
}
