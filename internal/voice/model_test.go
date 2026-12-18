package voice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureModelDownloadsAndVerifies(t *testing.T) {
	payload := []byte("fake-model-bytes")
	sum := sha256.Sum256(payload)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(payload)
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "m directed", "model.bin")
	if err := ensureModelFrom(context.Background(), path, srv.URL, hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(payload) {
		t.Fatalf("modelo descargado mal: %v %q", err, got)
	}
}

func TestEnsureModelRejectsBadChecksum(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("otro"))
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "model.bin")
	if err := ensureModelFrom(context.Background(), path, srv.URL, "0000"); err == nil {
		t.Fatal("checksum incorrecto debe rechazarse")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("no debe quedar modelo con checksum malo")
	}
}
