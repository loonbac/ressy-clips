package upload

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// fakeRclone emula `copy` (copia al destino) y `lsjson` (tamaño real del destino).
func fakeRclone(t *testing.T, fail bool) string {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "rclone-fake")
	body := "#!/bin/sh\n" +
		"strip() { printf %s \"${1#local:}\"; }\n" +
		"if [ \"$1\" = \"copy\" ]; then\n" +
		"  src=\"$2\"; dst=$(strip \"$3\")\n"
	if fail {
		body += "  exit 1\n"
	} else {
		body += "  mkdir -p \"$dst\"\n" +
			"  cp \"$src\" \"$dst/$(basename \"$src\")\"\n"
	}
	body += "  exit 0\n" +
		"fi\n" +
		"if [ \"$1\" = \"lsjson\" ]; then\n" +
		"  f=$(strip \"$2\")\n" +
		"  printf '[{\"Size\":%s}]' \"$(stat -c%s \"$f\")\"\n" +
		"  exit 0\n" +
		"fi\n" +
		"exit 1\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

func TestUploadDeletesLocalAfterVerifiedCopy(t *testing.T) {
	remoteDir := t.TempDir()
	up := &RcloneUploader{Bin: fakeRclone(t, false), Remote: "local", Dest: remoteDir}
	// El remoto fake es una ruta local: rclone real acepta "local:/ruta"; el fake usa dst tal cual.
	local := filepath.Join(t.TempDir(), "clip.mp4")
	if err := os.WriteFile(local, []byte("contenido-del-clip"), 0o644); err != nil {
		t.Fatal(err)
	}
	// remoteDir() compone "local:<dest>"; con dest absoluto queda "local:/tmp/...".
	if err := up.Upload(context.Background(), local); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(local); !os.IsNotExist(err) {
		t.Fatalf("el local debía borrarse tras subir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(remoteDir, "clip.mp4")); err != nil {
		t.Fatalf("el remoto no recibió el clip: %v", err)
	}
}

func TestUploadFailureKeepsLocal(t *testing.T) {
	up := &RcloneUploader{Bin: fakeRclone(t, true), Remote: "local", Dest: t.TempDir()}
	local := filepath.Join(t.TempDir(), "clip.mp4")
	os.WriteFile(local, []byte("x"), 0o644)
	if err := up.Upload(context.Background(), local); err == nil {
		t.Fatal("rclone fallando debe devolver error")
	}
	if _, err := os.Stat(local); err != nil {
		t.Fatalf("el local no debe borrarse si la subida falla: %v", err)
	}
}
