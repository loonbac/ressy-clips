package capture

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"sort"
)

// salidaNiri es la parte de `niri msg -j outputs` que decide la pantalla a grabar.
type salidaNiri struct {
	Logical struct {
		Width  int `json:"width"`
		Height int `json:"height"`
	} `json:"logical"`
}

// landscapeOutput elige la salida horizontal (ancho > alto) de mayor área;
// es la pantalla 1080p landscape en una setup con una salida vertical.
// Devuelve error si ninguna salida es landscape.
func landscapeOutput(data []byte) (string, error) {
	var outputs map[string]salidaNiri
	if err := json.Unmarshal(data, &outputs); err != nil {
		return "", fmt.Errorf("interpretar salidas de niri: %w", err)
	}
	type candidata struct {
		nombre string
		area   int
	}
	var candidatas []candidata
	for nombre, o := range outputs {
		if o.Logical.Width > o.Logical.Height && o.Logical.Width > 0 {
			candidatas = append(candidatas, candidata{nombre, o.Logical.Width * o.Logical.Height})
		}
	}
	if len(candidatas) == 0 {
		return "", fmt.Errorf("ninguna salida landscape en niri")
	}
	sort.Slice(candidatas, func(i, j int) bool {
		if candidatas[i].area != candidatas[j].area {
			return candidatas[i].area > candidatas[j].area
		}
		return candidatas[i].nombre < candidatas[j].nombre
	})
	return candidatas[0].nombre, nil
}

// DetectLandscapeOutput consulta a niri y devuelve su salida landscape principal.
func DetectLandscapeOutput(ctx context.Context, niriBin string) (string, error) {
	out, err := exec.CommandContext(ctx, niriBin, "msg", "-j", "outputs").Output()
	if err != nil {
		return "", fmt.Errorf("consultar salidas a niri (%s): %w", niriBin, err)
	}
	return landscapeOutput(out)
}
