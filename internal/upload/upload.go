// Package upload sube los clips locales a un remoto rclone (Google Drive) en
// segundo plano y borra el archivo local solo tras verificar la subida. Sin
// remoto configurado este paquete no se usa y los clips quedan locales.
package upload

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Uploader sube un archivo y lo borra localmente tras verificarlo.
type Uploader interface {
	Upload(ctx context.Context, path string) error
}

// RcloneUploader usa el binario rclone contra <remote>:<destPath>.
type RcloneUploader struct {
	Bin     string
	Remote  string
	Dest    string // carpeta destino dentro del remoto
	Timeout time.Duration
}

func (r *RcloneUploader) remoteDir() string {
	return r.Remote + ":" + strings.TrimSuffix(r.Dest, "/")
}

func (r *RcloneUploader) remoteSize(ctx context.Context, name string) (int64, error) {
	target := r.remoteDir() + "/" + name
	out, err := exec.CommandContext(ctx, r.Bin, "lsjson", target).CombinedOutput()
	if err != nil {
		return 0, fmt.Errorf("rclone lsjson %s: %w: %s", target, err, strings.TrimSpace(string(out)))
	}
	var entries []struct {
		Size int64 `json:"Size"`
	}
	if err := json.Unmarshal(out, &entries); err != nil || len(entries) == 0 {
		return 0, fmt.Errorf("rclone lsjson %s: respuesta inesperada", target)
	}
	return entries[0].Size, nil
}

// Upload copia el archivo al remoto, verifica que el tamaño remoto coincide
// y solo entonces borra el local.
func (r *RcloneUploader) Upload(ctx context.Context, path string) error {
	if r.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.Timeout)
		defer cancel()
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat clip: %w", err)
	}
	out, err := exec.CommandContext(ctx, r.Bin, "copy", path, r.remoteDir(), "--transfers", "1", "--checkers", "1").CombinedOutput()
	if err != nil {
		return fmt.Errorf("rclone copy %s: %w: %s", path, err, strings.TrimSpace(string(out)))
	}
	remoteSize, err := r.remoteSize(ctx, filepath.Base(path))
	if err != nil {
		return err
	}
	if remoteSize != info.Size() {
		return fmt.Errorf("tamaño remoto %d != local %d en %s (no se borra)", remoteSize, info.Size(), filepath.Base(path))
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("borrar clip ya subido: %w", err)
	}
	log.Printf("clip subido y borrado local: %s -> %s", filepath.Base(path), r.remoteDir())
	return nil
}

// Run escanea periódicamente la carpeta de clips y sube lo pendiente.
// Un fallo no pierde el archivo: se reintenta con espera creciente por archivo
// (aquí, con siguiente intento pasado 1 minuto; logueado una vez por intento).
func Run(ctx context.Context, dir string, up Uploader, onDone func(path string, err error)) {
	nextTry := map[string]time.Time{}
	tick := func() {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return // la carpeta puede aún no existir hasta el primer clip
		}
		var files []string
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".mp4") {
				files = append(files, filepath.Join(dir, e.Name()))
			}
		}
		sort.Strings(files)
		for _, path := range files {
			if t, ok := nextTry[path]; ok && time.Now().Before(t) {
				continue
			}
			if err := up.Upload(ctx, path); err != nil {
				nextTry[path] = time.Now().Add(time.Minute)
				if onDone != nil {
					onDone(path, err)
				}
				continue
			}
			delete(nextTry, path)
			if onDone != nil {
				onDone(path, nil)
			}
		}
	}
	tick()
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			tick()
		}
	}
}
