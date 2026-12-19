package audio

import (
	"testing"
	"time"
)

func dumpJSON(t *testing.T, s string) Dump {
	t.Helper()
	d, err := ParseDump([]byte(s))
	if err != nil {
		t.Fatalf("ParseDump: %v", err)
	}
	return d
}

// Un volcado con dos buses, un stream de Discord y uno de escritorio: solo
// falta enlazar cada stream a su bus en los canales que corresponden.
func TestMissingLinksClassifiesDiscordAndDesktop(t *testing.T) {
	d := dumpJSON(t, `[
	 {"id":10,"type":"PipeWire:Interface:Node","info":{"props":{"node.name":"ressy_escritorio","media.class":"Audio/Sink"}}},
	 {"id":11,"type":"PipeWire:Interface:Node","info":{"props":{"node.name":"ressy_discord","media.class":"Audio/Sink"}}},
	 {"id":20,"type":"PipeWire:Interface:Node","info":{"props":{"node.name":"Equibop","media.class":"Stream/Output/Audio","application.name":"Equibop","application.process.binary":"equibop"}}},
	 {"id":21,"type":"PipeWire:Interface:Node","info":{"props":{"node.name":"Helium","media.class":"Stream/Output/Audio","application.name":"Helium","application.process.binary":"helium"}}},
	 {"id":30,"type":"PipeWire:Interface:Port","info":{"props":{"node.id":10,"port.name":"playback_FL","port.direction":"in","audio.channel":"FL"}}},
	 {"id":31,"type":"PipeWire:Interface:Port","info":{"props":{"node.id":10,"port.name":"playback_FR","port.direction":"in","audio.channel":"FR"}}},
	 {"id":32,"type":"PipeWire:Interface:Port","info":{"props":{"node.id":11,"port.name":"playback_FL","port.direction":"in","audio.channel":"FL"}}},
	 {"id":33,"type":"PipeWire:Interface:Port","info":{"props":{"node.id":11,"port.name":"playback_FR","port.direction":"in","audio.channel":"FR"}}},
	 {"id":40,"type":"PipeWire:Interface:Port","info":{"props":{"node.id":20,"port.name":"output_FL","port.direction":"out","audio.channel":"FL"}}},
	 {"id":41,"type":"PipeWire:Interface:Port","info":{"props":{"node.id":20,"port.name":"output_FR","port.direction":"out","audio.channel":"FR"}}},
	 {"id":42,"type":"PipeWire:Interface:Port","info":{"props":{"node.id":21,"port.name":"output_FL","port.direction":"out","audio.channel":"FL"}}},
	 {"id":43,"type":"PipeWire:Interface:Port","info":{"props":{"node.id":21,"port.name":"output_FR","port.direction":"out","audio.channel":"FR"}}}
	]`)
	esc, dis := BusIDs(d)
	if esc != 10 || dis != 11 {
		t.Fatalf("BusIDs = %d,%d quiero 10,11", esc, dis)
	}
	links := MissingLinks(d, esc, dis)
	if len(links) != 4 {
		t.Fatalf("quiero 4 enlaces (FL/FR de 2 streams), hay %d: %+v", len(links), links)
	}
	discord := 0
	for _, l := range links {
		if l.InNode != esc && l.InNode != dis {
			t.Fatalf("enlace a nodo inesperado: %+v", l)
		}
		if l.OutNode == 20 && l.InNode != dis {
			t.Fatalf("el stream de Discord debe ir al bus discord, %+v", l)
		}
		if l.OutNode == 21 && l.InNode != esc {
			t.Fatalf("el stream de escritorio debe ir al bus escritorio, %+v", l)
		}
		if l.Discord {
			discord++
		}
	}
	if discord != 2 {
		t.Fatalf("quiero 2 enlaces marcados Discord, hay %d", discord)
	}
}

// Un enlace ya existente no se vuelve a proponer (no duplicar).
func TestMissingLinksSkipsExistingLinks(t *testing.T) {
	d := dumpJSON(t, `[
	 {"id":10,"type":"PipeWire:Interface:Node","info":{"props":{"node.name":"ressy_escritorio","media.class":"Audio/Sink"}}},
	 {"id":11,"type":"PipeWire:Interface:Node","info":{"props":{"node.name":"ressy_discord","media.class":"Audio/Sink"}}},
	 {"id":20,"type":"PipeWire:Interface:Node","info":{"props":{"node.name":"Equibop","media.class":"Stream/Output/Audio","application.name":"Equibop"}}},
	 {"id":40,"type":"PipeWire:Interface:Port","info":{"props":{"node.id":20,"port.name":"output_FL","port.direction":"out","audio.channel":"FL"}}},
	 {"id":41,"type":"PipeWire:Interface:Port","info":{"props":{"node.id":20,"port.name":"output_FR","port.direction":"out","audio.channel":"FR"}}},
	 {"id":32,"type":"PipeWire:Interface:Port","info":{"props":{"node.id":11,"port.name":"playback_FL","port.direction":"in","audio.channel":"FL"}}},
	 {"id":33,"type":"PipeWire:Interface:Port","info":{"props":{"node.id":11,"port.name":"playback_FR","port.direction":"in","audio.channel":"FR"}}},
	 {"id":99,"type":"PipeWire:Interface:Link","info":{"props":{"link.output.node":20,"link.output.port":40,"link.input.node":11,"link.input.port":32}}}
	]`)
	links := MissingLinks(d, 10, 11)
	if len(links) != 1 || links[0].OutPort != 41 {
		t.Fatalf("solo debe faltar el canal FR, got %+v", links)
	}
}

// La clasificación reconoce Equibop/Discord/Vesktop sin distinguir mayúsculas.
func TestIsDiscordStream(t *testing.T) {
	cases := []struct {
		n    Node
		want bool
	}{
		{Node{App: "Equibop", Bin: "equibop", Name: "Equibop"}, true},
		{Node{App: "Discord", Bin: ".Discord-wrapped"}, true},
		{Node{App: "vesktop", Name: "Vesktop"}, true},
		{Node{App: "Helium", Bin: "helium", Name: "Helium"}, false},
		{Node{Name: "output.dolphin_stream"}, false},
		{Node{}, false},
		// Un título de pestaña con «discord» no convierte al navegador en Discord.
		{Node{App: "Helium", Bin: "helium", Name: "Helium", Media: "Discord - chat"}, false},
	}
	for _, c := range cases {
		if got := IsDiscordStream(c.n); got != c.want {
			t.Errorf("IsDiscordStream(%+v) = %v, quiero %v", c.n, got, c.want)
		}
	}
}

// ParseDump ignora objetos eliminados (info: null) y extrae props de nodos,
// puertos y enlaces.
func TestParseDumpSkipsRemovedAndReadsLinks(t *testing.T) {
	d := dumpJSON(t, `[
	 {"id":5,"type":"PipeWire:Interface:SecurityContext"},
	 {"id":7,"type":"PipeWire:Interface:Node","info":null},
	 {"id":10,"type":"PipeWire:Interface:Node","info":{"props":{"node.name":"X","media.class":"Stream/Output/Audio"}}},
	 {"id":20,"type":"PipeWire:Interface:Port","info":{"props":{"node.id":10,"port.name":"output_FL","port.direction":"out","audio.channel":"FL"}}},
	 {"id":30,"type":"PipeWire:Interface:Link","info":{"props":{"link.output.node":10,"link.output.port":20,"link.input.node":11,"link.input.port":31}}}
	]`)
	if len(d.Nodes) != 1 || d.Nodes[0].Name != "X" {
		t.Fatalf("nodos = %+v", d.Nodes)
	}
	if len(d.Ports) != 1 || d.Ports[0].NodeID != 10 || d.Ports[0].Name != "output_FL" || d.Ports[0].Channel != "FL" {
		t.Fatalf("puertos = %+v", d.Ports)
	}
	if len(d.Links) != 1 || d.Links[0].OutPort != 20 || d.Links[0].InPort != 31 {
		t.Fatalf("links = %+v", d.Links)
	}
}

// DiscordActiveBetween responde por solape de intervalos de actividad.
func TestDiscordActiveBetween(t *testing.T) {
	base := time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC)
	r := &Router{now: func() time.Time { return base.Add(10 * time.Minute) }}
	r.mu.Lock()
	r.discord = []discordInterval{
		{stream: 1, start: base, end: base.Add(2 * time.Minute)},
	}
	r.mu.Unlock()
	if !r.DiscordActiveBetween(base.Add(30*time.Second), base.Add(90*time.Second)) {
		t.Fatal("ventana dentro del intervalo debe dar true")
	}
	if !r.DiscordActiveBetween(base.Add(90*time.Second), base.Add(3*time.Minute)) {
		t.Fatal("ventana que solapa parcialmente debe dar true")
	}
	if r.DiscordActiveBetween(base.Add(3*time.Minute), base.Add(4*time.Minute)) {
		t.Fatal("ventana posterior al intervalo debe dar false")
	}
}

// Un intervalo abierto (Discord sigue activo) cubre hasta ahora.
func TestDiscordActiveBetweenOpenInterval(t *testing.T) {
	base := time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC)
	r := &Router{now: func() time.Time { return base.Add(5 * time.Minute) }}
	r.mu.Lock()
	r.discord = []discordInterval{{stream: 1, start: base}}
	r.mu.Unlock()
	if !r.DiscordActiveBetween(base.Add(4*time.Minute), base.Add(6*time.Minute)) {
		t.Fatal("un intervalo abierto debe cubrir hasta ahora")
	}
	if r.DiscordActiveBetween(base.Add(-10*time.Minute), base.Add(-1*time.Second)) {
		t.Fatal("ventana antes del inicio no solapa")
	}
}

// noteDiscordStreams abre y cierra intervalos según los streams vivos.
func TestNoteDiscordStreamsOpensAndClosesIntervals(t *testing.T) {
	base := time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC)
	now := base
	r := &Router{now: func() time.Time { return now }}
	live := dumpJSON(t, `[{"id":20,"type":"PipeWire:Interface:Node","info":{"props":{"node.name":"Equibop","media.class":"Stream/Output/Audio","application.name":"Equibop"}}}]`)
	r.noteDiscordStreams(live)
	now = base.Add(30 * time.Second)
	if !r.DiscordActiveBetween(base, now) {
		t.Fatal("con el stream vivo la ventana debe solapar")
	}
	// el stream desaparece
	empty := dumpJSON(t, `[]`)
	now = base.Add(time.Minute)
	r.noteDiscordStreams(empty)
	if r.DiscordActiveBetween(base.Add(90*time.Second), base.Add(2*time.Minute)) {
		t.Fatal("tras cerrar el stream, una ventana posterior no debe solapar")
	}
	if !r.DiscordActiveBetween(base.Add(15*time.Second), base.Add(45*time.Second)) {
		t.Fatal("el intervalo cerrado debe seguir cubriendo su tramo")
	}
}
