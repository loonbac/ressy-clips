// Package config persiste los ajustes del daemon en JSON (XDG_CONFIG_HOME o
// ~/.config/ressy-clips/config.json). Los flags de CLI mandan sobre el archivo;
// la TUI escribe el archivo.
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Config es el conjunto completo de ajustes del daemon.
type Config struct {
	Backend            string `json:"backend"`
	DRIDevice          string `json:"dri_device"`
	RecorderBin        string `json:"recorder_bin"`
	FFmpegBin          string `json:"ffmpeg_bin"`
	FFProbeBin         string `json:"ffprobe_bin"`
	NiriBin            string `json:"niri_bin"`
	Output             string `json:"output"`
	MonitorSource      string `json:"monitor_source"`
	MicSource          string `json:"mic_source"`
	ClipsDir           string `json:"clips_dir"`
	SegmentsDir        string `json:"segments_dir"`
	RetentionMinutes   int    `json:"retention_minutes"`
	SegmentSeconds     int    `json:"segment_seconds"`
	Framerate          int    `json:"framerate"`
	BitrateMbps        int    `json:"bitrate_mbps"`
	MaxClipSeconds     int    `json:"max_clip_seconds"`
	DefaultClipSeconds int    `json:"default_clip_seconds"`
	WhisperBin         string `json:"whisper_bin"`
	WhisperModel       string `json:"whisper_model"`
	WhisperLang        string `json:"whisper_lang"`
	NoVoice            bool   `json:"no_voice"`
	NoFeedback         bool   `json:"no_feedback"`
	NoDamage           bool   `json:"no_damage"`    // captura continua (wf-recorder --no-damage)
	SoundVolume        int    `json:"sound_volume"` // 0-100, volumen del sonido de clip
}

func homeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return home
}

// Defaults devuelve los valores actuales del daemon.
func Defaults() Config {
	return Config{
		Backend:            "wf",
		DRIDevice:          "/dev/dri/card1",
		RecorderBin:        "wf-recorder",
		FFmpegBin:          "ffmpeg",
		FFProbeBin:         "ffprobe",
		NiriBin:            "niri",
		RetentionMinutes:   5,
		SegmentSeconds:     2, // segmentos cortos: el clip se puede extraer hasta ~2 s tras la frase
		Framerate:          60,
		BitrateMbps:        12,
		MaxClipSeconds:     300,
		DefaultClipSeconds: 30,
		WhisperBin:         "whisper-cli",
		WhisperLang:        "es",
		SoundVolume:        80,
		NoDamage:           true, // continuo por defecto: muestreo uniforme (sin tirones de cadencia)

		ClipsDir:    filepath.Join(homeDir(), "Videos", "Ressy-Clips"),
		SegmentsDir: filepath.Join(os.TempDir(), "ressy-clips", "segments"),
	}
}

// DefaultPath es la ruta XDG del archivo de configuración.
func DefaultPath() string {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		base = filepath.Join(homeDir(), ".config")
	}
	return filepath.Join(base, "ressy-clips", "config.json")
}

// Load lee el archivo si existe; si no, devuelve los defaults sin error.
func Load(path string) (Config, error) {
	cfg := Defaults()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return cfg, nil
	}
	if err != nil {
		return cfg, fmt.Errorf("leer configuración %s: %w", path, err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("interpretar configuración %s: %w", path, err)
	}
	cfg.ClipsDir = ExpandHome(cfg.ClipsDir)
	return cfg, nil
}

// ExpandHome recorta espacios y expande ~ y ~/ contra el home del usuario:
// las rutas se consumen por argv (sin shell), así que sin esto una ubicación
// como ~/GoogleDrive/Ressy-Clips sería una ruta relativa literal.
func ExpandHome(path string) string {
	path = strings.TrimSpace(path)
	if path == "~" {
		return homeDir()
	}
	if strings.HasPrefix(path, "~/") {
		return filepath.Join(homeDir(), path[2:])
	}
	return path
}

// Save escribe la configuración de forma atómica (temporal + rename).
func (c Config) Save(path string) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("crear carpeta de configuración: %w", err)
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("escribir configuración: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("guardar configuración: %w", err)
	}
	return nil
}

// Validate rechaza valores que dejarían el daemon sin buffer utilizable.
func (c Config) Validate() error {
	if c.Backend != "wf" && c.Backend != "kmsgrab" {
		return fmt.Errorf("backend %q no válido (wf|kmsgrab)", c.Backend)
	}
	if c.RetentionMinutes < 1 {
		return fmt.Errorf("retention_minutes debe ser >= 1 (con 0 la poda borraría todo)")
	}
	if c.SegmentSeconds < 1 {
		return fmt.Errorf("segment_seconds debe ser >= 1")
	}
	if c.Framerate < 1 {
		return fmt.Errorf("framerate debe ser >= 1")
	}
	if c.BitrateMbps < 1 {
		return fmt.Errorf("bitrate_mbps debe ser >= 1")
	}
	if c.SoundVolume < 0 || c.SoundVolume > 100 {
		return fmt.Errorf("sound_volume fuera de rango (0-100): %d", c.SoundVolume)
	}
	if c.MaxClipSeconds < 1 || c.DefaultClipSeconds < 1 || c.DefaultClipSeconds > c.MaxClipSeconds {
		return fmt.Errorf("duraciones de clip no válidas (default %ds, máximo %ds)", c.DefaultClipSeconds, c.MaxClipSeconds)
	}
	return nil
}

// Retention devuelve la retención como Duration.
func (c Config) Retention() time.Duration {
	return time.Duration(c.RetentionMinutes) * time.Minute
}
