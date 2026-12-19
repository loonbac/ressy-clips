package voice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Modelo por defecto: base cuantizado multilingüe (español suficiente para
// órdenes cortas, ~57 MB). Descarga única a datos locales del usuario.
const (
	DefaultModelURL    = "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-base-q5_1.bin"
	DefaultModelSHA256 = "422f1ae452ade6f30a004d7e5c6a43195e4433bc370bf23fac9cc591f01a8898"
	// Modelo de confirmación (pasadas neutra/sin prompt): más preciso en
	// segmentos cortos que el base; se descarga solo en segundo plano.
	SmallModelURL    = "https://huggingface.co/ggerganov/whisper.cpp/resolve/main/ggml-small-q5_1.bin"
	SmallModelSHA256 = "ae85e4a935d7a567bd102fe55afc16bb595bdb618e11b2fc7591bc08120411bb"
)

// DefaultModelPath es donde vive el modelo si el usuario no configuró otro.
func DefaultModelPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "ggml-base-q5_1.bin"
	}
	return filepath.Join(home, ".local", "share", "ressy-clips", "models", "ggml-base-q5_1.bin")
}

// EnsureModel descarga el modelo por defecto si falta (verificando sha256).
func EnsureModel(ctx context.Context, path string) error {
	return ensureModelFrom(ctx, path, DefaultModelURL, DefaultModelSHA256)
}

// DefaultSmallModelPath es donde vive el modelo de confirmación.
func DefaultSmallModelPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "ggml-small-q5_1.bin"
	}
	return filepath.Join(home, ".local", "share", "ressy-clips", "models", "ggml-small-q5_1.bin")
}

// EnsureSmallModel descarga el modelo de confirmación si falta.
func EnsureSmallModel(ctx context.Context) error {
	return ensureModelFrom(ctx, DefaultSmallModelPath(), SmallModelURL, SmallModelSHA256)
}

func ensureModelFrom(ctx context.Context, path, url, wantSHA string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("crear carpeta del modelo: %w", err)
	}
	client := &http.Client{Timeout: 10 * time.Minute}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("descargar modelo whisper: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("descargar modelo whisper: HTTP %d", resp.StatusCode)
	}
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, h), resp.Body); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("guardar modelo whisper: %w", err)
	}
	f.Close()
	if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, wantSHA) {
		os.Remove(tmp)
		return fmt.Errorf("checksum del modelo no coincide (recibido %s)", got)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("instalar modelo whisper: %w", err)
	}
	return nil
}
