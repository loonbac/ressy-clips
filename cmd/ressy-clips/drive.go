package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/loonbac/ressy-clips/internal/config"
)

// runDriveConnect deja Google Drive listo con un solo paso del usuario (el
// login en el navegador que abre rclone). Idempotente: si el remoto ya existe,
// solo fija drive_remote en la configuración.
func runDriveConnect(ctx context.Context) int {
	cfgPath := configPathFromArgs(os.Args[1:])
	cfg, err := config.Load(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "configuración: %v\n", err)
		return 1
	}
	confPath := rcloneConfigPath()
	if remoteExists(confPath, "drive") {
		cfg.DriveRemote = "drive"
		if cfg.DrivePath == "" {
			cfg.DrivePath = "ressy-clips"
		}
		if err := cfg.Save(cfgPath); err != nil {
			fmt.Fprintf(os.Stderr, "guardar configuración: %v\n", err)
			return 1
		}
		fmt.Println("Google Drive ya estaba conectado (remoto drive).")
		return 0
	}
	fmt.Println("Abriendo el acceso a Google Drive… inicia sesión en el navegador cuando se abra.")
	token, err := authorizeDrive(ctx, cfg.RcloneBin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "autorización de Drive: %v\n", err)
		return 1
	}
	if err := os.MkdirAll(filepath.Dir(confPath), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "crear carpeta rclone: %v\n", err)
		return 1
	}
	if err := appendRemoteSection(confPath, buildRemoteSection(token)); err != nil {
		fmt.Fprintf(os.Stderr, "guardar remoto rclone: %v\n", err)
		return 1
	}
	cfg.DriveRemote = "drive"
	if cfg.DrivePath == "" {
		cfg.DrivePath = "ressy-clips"
	}
	if err := cfg.Save(cfgPath); err != nil {
		fmt.Fprintf(os.Stderr, "guardar configuración: %v\n", err)
		return 1
	}
	fmt.Println("Google Drive conectado. Tus clips se subirán solos y se borrarán de esta PC al verificarse.")
	return 0
}

func rcloneConfigPath() string {
	if p := os.Getenv("RCLONE_CONFIG"); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "rclone.conf"
	}
	return filepath.Join(home, ".config", "rclone", "rclone.conf")
}

func remoteExists(confPath, name string) bool {
	data, err := os.ReadFile(confPath)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "["+name+"]" {
			return true
		}
	}
	return false
}

// authorizeDrive ejecuta `rclone authorize drive scope=drive` heredando la
// terminal (el usuario ve la URL y completa el login) y captura el token JSON.
func authorizeDrive(ctx context.Context, rcloneBin string) (string, error) {
	cmd := exec.CommandContext(ctx, rcloneBin, "authorize", "drive", "scope=drive")
	var captured bytes.Buffer
	cmd.Stdout = &teeWriter{w: os.Stdout, buf: &captured}
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("ejecutar rclone authorize: %w", err)
	}
	return parseAuthorizeToken(captured.String())
}

type teeWriter struct {
	w   *os.File
	buf *bytes.Buffer
}

func (t *teeWriter) Write(p []byte) (int, error) {
	t.buf.Write(p)
	return t.w.Write(p)
}

// parseAuthorizeToken extrae el JSON del token de la salida de rclone authorize.
func parseAuthorizeToken(out string) (string, error) {
	start := strings.Index(out, "{")
	if start < 0 {
		return "", fmt.Errorf("rclone no devolvió un token")
	}
	var token map[string]any
	dec := json.NewDecoder(strings.NewReader(out[start:]))
	if err := dec.Decode(&token); err != nil {
		return "", fmt.Errorf("interpretar token de rclone: %w", err)
	}
	if token["access_token"] == nil || token["refresh_token"] == nil {
		return "", fmt.Errorf("token de rclone incompleto")
	}
	compact, err := json.Marshal(token)
	if err != nil {
		return "", err
	}
	return string(compact), nil
}

func buildRemoteSection(tokenJSON string) string {
	return "[drive]\ntype = drive\nscope = drive\ntoken = " + tokenJSON + "\n"
}

func appendRemoteSection(confPath, section string) error {
	existing, err := os.ReadFile(confPath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	content := string(existing)
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	return os.WriteFile(confPath, []byte(content+section), 0o600)
}
