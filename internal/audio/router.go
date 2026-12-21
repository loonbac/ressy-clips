// Package audio separa el audio del escritorio en buses PipeWire para que un
// clip pueda llevar pistas distintas: escritorio sin Discord, micrófono y
// Discord. Crea dos sumideros virtuales (null-sinks) y enlaza cada stream de
// salida por fan-out a su bus, sin quitarle su salida física: el usuario sigue
// oyendo igual.
package audio

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Nombres de los buses y de sus monitores (fuentes Pulse que lee la captura).
const (
	BusEscritorio     = "ressy_escritorio"
	BusDiscord        = "ressy_discord"
	MonitorEscritorio = BusEscritorio + ".monitor"
	MonitorDiscord    = BusDiscord + ".monitor"
)

// DiscordApps son los nombres de aplicación/proceso/nodo que identifican el
// audio de Discord/Equibop. Se comparan en minúsculas.
var DiscordApps = []string{"equibop", "discord", "vesktop"}

// Dump es el subconjunto de `pw-dump` que necesita el router.
type Dump struct {
	Nodes []Node
	Ports []Port
	Links []Link
}

type Node struct {
	ID    int
	Type  string
	Name  string // node.name
	Class string // media.class
	App   string // application.name
	Bin   string // application.process.binary
	Media string // media.name
}

type Port struct {
	ID        int
	NodeID    int
	Name      string // port.name, p. ej. output_FL / playback_FL
	Direction string // "in" / "out"
	Channel   string // audio.channel (FL, FR, MONO), puede faltar
}

type Link struct {
	OutNode int
	OutPort int
	InNode  int
	InPort  int
}

type rawDumpObject struct {
	ID   int             `json:"id"`
	Type string          `json:"type"`
	Info json.RawMessage `json:"info"`
}

// GraphState mantiene el subconjunto vivo del grafo PipeWire actualizado a
// partir de los volcados incrementales de `pw-dump --monitor`.
type GraphState struct {
	nodes map[int]Node
	ports map[int]Port
	links map[int]Link
}

// ApplyJSON aplica un array JSON emitido por `pw-dump` o `pw-dump --monitor`
// sobre el estado acumulado y devuelve true si cambió algún Node, Port o Link.
func (g *GraphState) ApplyJSON(data []byte) (bool, error) {
	var raw []rawDumpObject
	if err := json.Unmarshal(data, &raw); err != nil {
		return false, fmt.Errorf("parsear pw-dump: %w", err)
	}
	return g.applyObjects(raw), nil
}

func (g *GraphState) applyObjects(raw []rawDumpObject) bool {
	if g.nodes == nil {
		g.nodes = map[int]Node{}
		g.ports = map[int]Port{}
		g.links = map[int]Link{}
	}
	touched := false
	for _, o := range raw {
		if len(o.Info) == 0 || string(o.Info) == "null" {
			if _, ok := g.nodes[o.ID]; ok {
				delete(g.nodes, o.ID)
				touched = true
			}
			if _, ok := g.ports[o.ID]; ok {
				delete(g.ports, o.ID)
				touched = true
			}
			if _, ok := g.links[o.ID]; ok {
				delete(g.links, o.ID)
				touched = true
			}
			continue
		}
		if o.Type != "PipeWire:Interface:Node" && o.Type != "PipeWire:Interface:Port" && o.Type != "PipeWire:Interface:Link" {
			continue
		}
		var info struct {
			Props map[string]any `json:"props"`
		}
		if err := json.Unmarshal(o.Info, &info); err != nil {
			continue
		}
		str := func(key string) string {
			v, ok := info.Props[key]
			if !ok {
				return ""
			}
			if s, ok := v.(string); ok {
				return s
			}
			return ""
		}
		num := func(key string) int {
			v, ok := info.Props[key]
			if !ok {
				return 0
			}
			switch n := v.(type) {
			case float64:
				return int(n)
			case int:
				return n
			}
			return 0
		}
		switch o.Type {
		case "PipeWire:Interface:Node":
			g.nodes[o.ID] = Node{
				ID: o.ID, Type: o.Type,
				Name: str("node.name"), Class: str("media.class"),
				App: str("application.name"), Bin: str("application.process.binary"),
				Media: str("media.name"),
			}
			touched = true
		case "PipeWire:Interface:Port":
			g.ports[o.ID] = Port{
				ID: o.ID, NodeID: num("node.id"), Name: str("port.name"),
				Direction: str("port.direction"), Channel: str("audio.channel"),
			}
			touched = true
		case "PipeWire:Interface:Link":
			g.links[o.ID] = Link{
				OutNode: num("link.output.node"), OutPort: num("link.output.port"),
				InNode: num("link.input.node"), InPort: num("link.input.port"),
			}
			touched = true
		}
	}
	return touched
}

// Dump proyecta el estado vivo a slices para las funciones puras del router.
func (g *GraphState) Dump() Dump {
	d := Dump{
		Nodes: make([]Node, 0, len(g.nodes)),
		Ports: make([]Port, 0, len(g.ports)),
		Links: make([]Link, 0, len(g.links)),
	}
	for _, n := range g.nodes {
		d.Nodes = append(d.Nodes, n)
	}
	for _, p := range g.ports {
		d.Ports = append(d.Ports, p)
	}
	for _, l := range g.links {
		d.Links = append(d.Links, l)
	}
	return d
}

// ParseDump lee el JSON de `pw-dump` (un array de objetos con id/type/info).
func ParseDump(data []byte) (Dump, error) {
	var g GraphState
	if _, err := g.ApplyJSON(data); err != nil {
		return Dump{}, err
	}
	return g.Dump(), nil
}

// IsDiscordStream dice si un nodo de salida es audio de Discord/Equibop.
func IsDiscordStream(n Node) bool {
	// Solo identidad de la app (no media.name: el título de una pestaña del
	// navegador puede contener «discord» y no sería el cliente de Discord).
	for _, s := range []string{n.App, n.Bin, n.Name} {
		low := strings.ToLower(strings.TrimSpace(s))
		if low == "" {
			continue
		}
		for _, app := range DiscordApps {
			if strings.Contains(low, app) {
				return true
			}
		}
	}
	return false
}

// LinkSpec es un enlace que falta entre un puerto de salida de un stream y un
// puerto de entrada de un bus.
type LinkSpec struct {
	OutNode  int
	OutPort  int
	InNode   int
	InPort   int
	Discord  bool
	StreamID int
}

// MissingLinks calcula los enlaces que faltan para que cada stream de salida
// vivo esté enlazado a su bus (Discord o escritorio), emparejando canales
// (FL↔playback_FL, FR↔playback_FR). No toca los enlaces existentes.
func MissingLinks(d Dump, busEscritorio, busDiscord int) []LinkSpec {
	portsByNode := map[int][]Port{}
	for _, p := range d.Ports {
		portsByNode[p.NodeID] = append(portsByNode[p.NodeID], p)
	}
	exists := map[[4]int]bool{}
	for _, l := range d.Links {
		exists[[4]int{l.OutNode, l.OutPort, l.InNode, l.InPort}] = true
	}
	// Puertos de entrada de cada bus, por nombre (playback_FL/FR).
	busIn := func(id int) map[string]int {
		out := map[string]int{}
		for _, p := range portsByNode[id] {
			if p.Direction == "in" {
				out[p.Name] = p.ID
			}
		}
		return out
	}
	escIn := busIn(busEscritorio)
	disIn := busIn(busDiscord)
	var missing []LinkSpec
	for _, n := range d.Nodes {
		if n.Class != "Stream/Output/Audio" {
			continue
		}
		discord := IsDiscordStream(n)
		target := busEscritorio
		in := escIn
		if discord {
			target = busDiscord
			in = disIn
		}
		// Puertos de salida del stream, en orden de canal.
		var outs []Port
		for _, p := range portsByNode[n.ID] {
			if p.Direction == "out" {
				outs = append(outs, p)
			}
		}
		for i, op := range outs {
			want := "playback_FL"
			if op.Channel == "FR" || (op.Channel == "" && i == 1) {
				want = "playback_FR"
			}
			if op.Channel == "MONO" {
				want = "playback_FL"
			}
			ip, ok := in[want]
			if !ok {
				continue
			}
			key := [4]int{n.ID, op.ID, target, ip}
			if !exists[key] {
				missing = append(missing, LinkSpec{OutNode: n.ID, OutPort: op.ID, InNode: target, InPort: ip, Discord: discord, StreamID: n.ID})
			}
		}
	}
	return missing
}

// BusIDs busca los ids de nodo de los dos buses en un volcado.
func BusIDs(d Dump) (escritorio, discord int) {
	for _, n := range d.Nodes {
		if n.Class != "Audio/Sink" {
			continue
		}
		switch n.Name {
		case BusEscritorio:
			escritorio = n.ID
		case BusDiscord:
			discord = n.ID
		}
	}
	return
}

// Router mantiene los buses y los enlaces de los streams de salida.
type Router struct {
	mu        sync.Mutex
	discord   []discordInterval
	stopped   bool
	cmd       *exec.Cmd
	monCmd    *exec.Cmd
	stdin     interface{ Write([]byte) (int, error) }
	run       func(ctx context.Context, args ...string) ([]byte, error)
	runLink   func(ctx context.Context, args ...string) error
	pollEvery time.Duration
	now       func() time.Time
}

type discordInterval struct {
	stream int
	start  time.Time
	end    time.Time // cero mientras sigue activo
}

// NewRouter crea el router con los comandos reales (pw-cli, pw-dump, pw-link).
func NewRouter() *Router {
	return &Router{
		pollEvery: 2 * time.Second,
		now:       time.Now,
		run: func(ctx context.Context, args ...string) ([]byte, error) {
			return exec.CommandContext(ctx, args[0], args[1:]...).Output()
		},
		runLink: func(ctx context.Context, args ...string) error {
			return exec.CommandContext(ctx, args[0], args[1:]...).Run()
		},
	}
}

// Start crea los dos buses (un pw-cli persistente por stdin), espera a que
// PipeWire los publique (la captura abrirá sus monitores justo después) y
// arranca el vigilante que enlaza los streams por aplicación.
func (r *Router) Start(ctx context.Context) error {
	if err := r.startCLI(ctx); err != nil {
		return err
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		if data, err := r.run(ctx, "pw-dump"); err == nil {
			if d, err := ParseDump(data); err == nil {
				esc, dis := BusIDs(d)
				if esc != 0 && dis != 0 {
					break
				}
			}
		}
		if time.Now().After(deadline) {
			r.Stop()
			return fmt.Errorf("los buses de audio no aparecieron en PipeWire")
		}
		time.Sleep(50 * time.Millisecond)
	}
	go r.watch(ctx)
	return nil
}

func (r *Router) startCLI(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, "pw-cli")
	in, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("pw-cli stdin: %w", err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("pw-cli stdout: %w", err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("arrancar pw-cli: %w", err)
	}
	// Drenar la salida para que pw-cli no se bloquee.
	go func() {
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		for sc.Scan() {
		}
	}()
	// Crear ambos buses; sin linger, caen al cerrar pw-cli.
	for _, spec := range []struct{ name, desc string }{
		{BusEscritorio, "Ressy-Escritorio"},
		{BusDiscord, "Ressy-Discord"},
	} {
		line := fmt.Sprintf("create-node adapter { factory.name=support.null-audio-sink node.name=%s media.class=Audio/Sink audio.position=[FL FR] node.description=%s }\n", spec.name, spec.desc)
		if _, err := in.Write([]byte(line)); err != nil {
			return fmt.Errorf("crear bus %s: %w", spec.name, err)
		}
	}
	r.mu.Lock()
	r.cmd = cmd
	r.stdin = in
	r.mu.Unlock()
	return nil
}

// Stop cierra pw-cli y el monitor pw-dump (los buses desaparecen con pw-cli).
func (r *Router) Stop() {
	r.mu.Lock()
	r.stopped = true
	cmd, mon, in := r.cmd, r.monCmd, r.stdin
	r.mu.Unlock()
	if in != nil {
		if c, ok := in.(interface{ Close() error }); ok {
			_ = c.Close()
		}
	}
	if mon != nil && mon.Process != nil {
		_ = mon.Process.Kill()
	}
	if cmd != nil && cmd.Process != nil {
		if err := cmd.Process.Kill(); err != nil {
			// ya terminó
		}
	}
}

// watch escucha cambios de PipeWire mediante un único proceso `pw-dump --monitor`
// en lugar de hacer polling cada 2 s. Si el monitor cae inesperadamente, hace
// una reconciliación de respaldo y reintenta tras pollEvery.
func (r *Router) watch(ctx context.Context) {
	retryWait := r.pollEvery
	if retryWait <= 0 {
		retryWait = 2 * time.Second
	}
	for {
		err := r.runMonitor(ctx)
		r.mu.Lock()
		stopped := r.stopped
		r.mu.Unlock()
		if stopped || ctx.Err() != nil {
			return
		}
		if err != nil {
			log.Printf("audio: pw-dump --monitor terminó (%v); reintento en %s", err, retryWait)
		}
		r.reconcile(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(retryWait):
		}
	}
}

func (r *Router) runMonitor(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, "pw-dump", "--monitor", "--no-colors")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("stdout pw-dump --monitor: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("arrancar pw-dump --monitor: %w", err)
	}
	r.mu.Lock()
	if r.stopped {
		r.mu.Unlock()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil
	}
	r.monCmd = cmd
	r.mu.Unlock()

	readErr := r.consumeMonitor(ctx, out)
	if readErr != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	r.mu.Lock()
	if r.monCmd == cmd {
		r.monCmd = nil
	}
	r.mu.Unlock()
	if readErr != nil {
		return readErr
	}
	return waitErr
}

// consumeMonitor decodifica la secuencia de arrays JSON emitidos por
// `pw-dump --monitor` y reconcilia los enlaces solo cuando cambia algún Node,
// Port o Link. Si algún pw-link falla de forma transitoria, programa un
// reintento acotado (pollEvery) aunque no lleguen nuevos deltas.
func (r *Router) consumeMonitor(ctx context.Context, rd io.Reader) error {
	type decodeMsg struct {
		raw []rawDumpObject
		err error
	}
	msgs := make(chan decodeMsg, 1)
	go func() {
		defer close(msgs)
		for dec := json.NewDecoder(rd); ; {
			var raw []rawDumpObject
			err := dec.Decode(&raw)
			select {
			case msgs <- decodeMsg{raw: raw, err: err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()

	retryWait := r.pollEvery
	if retryWait <= 0 {
		retryWait = 2 * time.Second
	}
	var state GraphState
	inFlight := map[[4]int]bool{}
	var retryTimer *time.Timer
	var retryC <-chan time.Time
	defer func() {
		if retryTimer != nil {
			retryTimer.Stop()
		}
	}()

	reconcileNow := func() {
		d := state.Dump()
		liveNode := map[int]bool{}
		for _, n := range d.Nodes {
			liveNode[n.ID] = true
		}
		for _, l := range d.Links {
			delete(inFlight, [4]int{l.OutNode, l.OutPort, l.InNode, l.InPort})
		}
		for k := range inFlight {
			if !liveNode[k[0]] {
				delete(inFlight, k)
			}
		}
		if r.reconcileDumpWithPending(ctx, d, inFlight) {
			if retryTimer == nil {
				retryTimer = time.NewTimer(retryWait)
				retryC = retryTimer.C
			}
		} else if retryTimer != nil {
			retryTimer.Stop()
			retryTimer, retryC = nil, nil
		}
	}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-retryC:
			retryTimer = nil
			retryC = nil
			reconcileNow()
		case msg, ok := <-msgs:
			if !ok {
				return nil
			}
			if msg.err != nil {
				if errors.Is(msg.err, io.EOF) {
					return nil
				}
				return msg.err
			}
			if !state.applyObjects(msg.raw) {
				continue
			}
			reconcileNow()
		}
	}
}

func (r *Router) reconcile(ctx context.Context) {
	data, err := r.run(ctx, "pw-dump")
	if err != nil {
		return
	}
	d, err := ParseDump(data)
	if err != nil {
		return
	}
	r.reconcileDumpWithPending(ctx, d, nil)
}

func (r *Router) reconcileDumpWithPending(ctx context.Context, d Dump, inFlight map[[4]int]bool) bool {
	esc, dis := BusIDs(d)
	if esc == 0 || dis == 0 {
		return false
	}
	hadError := false
	for _, spec := range MissingLinks(d, esc, dis) {
		key := [4]int{spec.OutNode, spec.OutPort, spec.InNode, spec.InPort}
		if inFlight != nil && inFlight[key] {
			continue
		}
		if err := r.runLink(ctx, "pw-link", fmt.Sprintf("%d", spec.OutPort), fmt.Sprintf("%d", spec.InPort)); err != nil {
			log.Printf("audio: enlazar stream %d al bus: %v", spec.StreamID, err)
			hadError = true
			continue
		}
		if inFlight != nil {
			inFlight[key] = true
		}
	}
	r.noteDiscordStreams(d)
	return hadError
}

// noteDiscordStreams actualiza los intervalos de actividad de Discord según
// los streams vivos del último volcado.
func (r *Router) noteDiscordStreams(d Dump) {
	live := map[int]bool{}
	for _, n := range d.Nodes {
		if n.Class == "Stream/Output/Audio" && IsDiscordStream(n) {
			live[n.ID] = true
		}
	}
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	// Cerrar los intervalos activos cuyo stream ya no está.
	active := map[int]int{}
	for i := range r.discord {
		if r.discord[i].end.IsZero() {
			active[r.discord[i].stream] = i
		}
	}
	for id, idx := range active {
		if !live[id] {
			r.discord[idx].end = now
		}
	}
	for id := range live {
		if _, ok := active[id]; !ok {
			r.discord = append(r.discord, discordInterval{stream: id, start: now})
		}
	}
}

// DiscordActiveBetween dice si hubo un stream de Discord activo que solapa
// [start, end]. Se usa para omitir la pista Discord si no había Discord abierto
// en la ventana del clip.
func (r *Router) DiscordActiveBetween(start, end time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, iv := range r.discord {
		ivEnd := iv.end
		if ivEnd.IsZero() {
			ivEnd = r.now()
		}
		if iv.start.Before(end) && ivEnd.After(start) {
			return true
		}
	}
	return false
}
