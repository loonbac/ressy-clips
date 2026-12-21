package voice

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultServerIdleTimeout  = 5 * time.Minute
	serverStartupReadyTimeout = 20 * time.Second
)

// whisperServer mantiene un proceso whisper-server residente en 127.0.0.1 para
// evitar recargar el modelo en VRAM en cada enunciado. Se arranca bajo demanda
// y se apaga tras un periodo de inactividad o al llamar a Close.
type whisperServer struct {
	mu      sync.Mutex
	cmd     *exec.Cmd
	exited  chan struct{}
	baseURL string
	model   string
	vadPath string
	idle    *time.Timer
	idleGen uint64
	closed  bool
	client  *http.Client
}

// cappedBuffer retiene como máximo max bytes de stderr para diagnóstico de
// arranque sin crecer sin límite durante la vida del proceso residente.
type cappedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	rem := c.max - c.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			c.buf.Write(p[:rem])
		} else {
			c.buf.Write(p)
		}
	}
	return len(p), nil
}

func (c *cappedBuffer) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func newWhisperServer() *whisperServer {
	return &whisperServer{
		client: &http.Client{},
	}
}

func resolveWhisperServerBin(cliBin, serverBin string) string {
	if serverBin != "" {
		if p, err := exec.LookPath(serverBin); err == nil {
			return p
		}
		return ""
	}
	if cliBin != "" {
		if resolved, err := exec.LookPath(cliBin); err == nil {
			cand := filepath.Join(filepath.Dir(resolved), "whisper-server")
			if info, err := os.Stat(cand); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
				return cand
			}
		}
	}
	if p, err := exec.LookPath("whisper-server"); err == nil {
		return p
	}
	return ""
}

func freeLocalPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port, nil
}

func serverArgs(port int, model, lang, vadPath string) []string {
	args := []string{
		"--host", "127.0.0.1",
		"--port", strconv.Itoa(port),
		"-m", model,
		"-l", lang,
		"-t", "2",
	}
	if vadPath != "" {
		args = append(args, "--vad", "-vm", vadPath, "-vt", "0.50", "-vspd", "250", "-vsd", "100", "-vp", "30")
	}
	return args
}

func (s *whisperServer) ensureRunning(ctx context.Context, bin, model, lang, vadPath string, idleTimeout time.Duration) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return "", errors.New("whisper-server cerrado")
	}
	if s.cmd != nil && s.isAliveLocked() && s.model == model && s.vadPath == vadPath {
		s.resetIdleLocked(idleTimeout)
		return s.baseURL, nil
	}
	s.stopLocked()
	if err := s.startLocked(ctx, bin, model, lang, vadPath, vadPath); err != nil {
		if vadPath != "" && ctx.Err() == nil {
			if err2 := s.startLocked(ctx, bin, model, lang, "", vadPath); err2 == nil {
				s.resetIdleLocked(idleTimeout)
				return s.baseURL, nil
			}
		}
		return "", err
	}
	s.resetIdleLocked(idleTimeout)
	return s.baseURL, nil
}

func (s *whisperServer) startLocked(ctx context.Context, bin, model, lang, actualVAD, requestedVAD string) error {
	port, err := freeLocalPort()
	if err != nil {
		return err
	}
	args := serverArgs(port, model, lang, actualVAD)
	cmd := exec.Command(bin, args...)
	cmd.Env = whisperEnv(os.Environ())
	stderr := &cappedBuffer{max: 8192}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	if err := waitServerReady(ctx, s.client, baseURL, exited); err != nil {
		_ = cmd.Process.Kill()
		<-exited
		return fmt.Errorf("whisper-server arranque: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	s.cmd = cmd
	s.exited = exited
	s.baseURL = baseURL
	s.model = model
	s.vadPath = requestedVAD
	log.Printf("whisper-server activo en %s (modelo %s, vad=%v)", baseURL, filepath.Base(model), actualVAD != "")
	return nil
}

func waitServerReady(ctx context.Context, client *http.Client, baseURL string, exited <-chan struct{}) error {
	deadline := time.NewTimer(serverStartupReadyTimeout)
	defer deadline.Stop()
	ticker := time.NewTicker(40 * time.Millisecond)
	defer ticker.Stop()
	for {
		reqCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, baseURL+"/health", nil)
		if err == nil {
			resp, rerr := client.Do(req)
			cancel()
			if rerr == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode < 500 {
					return nil
				}
			}
		} else {
			cancel()
		}
		select {
		case <-exited:
			return errors.New("proceso terminó antes de quedar listo")
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return errors.New("timeout esperando a whisper-server")
		case <-ticker.C:
		}
	}
}

func (s *whisperServer) isAliveLocked() bool {
	if s.exited == nil {
		return false
	}
	select {
	case <-s.exited:
		return false
	default:
		return true
	}
}

func (s *whisperServer) resetIdleLocked(d time.Duration) {
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	s.idleGen++
	gen := s.idleGen
	if d <= 0 {
		return
	}
	s.idle = time.AfterFunc(d, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.idleGen == gen && s.cmd != nil {
			log.Printf("whisper-server detenido por inactividad (%s)", d)
			s.stopLocked()
		}
	})
}

func (s *whisperServer) stopLocked() {
	s.idleGen++
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
		if s.exited != nil {
			<-s.exited
		}
	}
	s.cmd = nil
	s.exited = nil
	s.baseURL = ""
	s.model = ""
	s.vadPath = ""
}

func (s *whisperServer) stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopLocked()
}

func (s *whisperServer) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.stopLocked()
}

func (s *whisperServer) infer(ctx context.Context, baseURL string, wav []byte, prompt string) (string, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "utt.wav")
	if err != nil {
		return "", err
	}
	if _, err := fw.Write(wav); err != nil {
		return "", err
	}
	if err := mw.WriteField("response_format", "text"); err != nil {
		return "", err
	}
	if prompt != "" {
		if err := mw.WriteField("prompt", prompt); err != nil {
			return "", err
		}
	}
	if err := mw.Close(); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/inference", &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := s.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("whisper-server HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return strings.TrimSpace(string(raw)), nil
}
