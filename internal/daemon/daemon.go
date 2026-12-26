// Package daemon manages one witherd process per private runtime directory.
package daemon

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/beastgotfried/witherdb/internal/httpapi"
)

const (
	lifecycleTimeout = 10 * time.Second
	probeTimeout     = 400 * time.Millisecond
	discoveryName    = "instance.json"
)

var ErrNotRunning = errors.New("witherd is not running")
var ErrAlreadyRunning = errors.New("witherd already has an owner")

type instance struct {
	Address string `json:"address"`
	Secret  string `json:"secret"`
}

func RuntimeDir() (string, error) {
	dir := os.Getenv("WITHERDB_RUNTIME_DIR")
	if dir != "" {
		if !filepath.IsAbs(dir) {
			return "", errors.New("WITHERDB_RUNTIME_DIR must be absolute")
		}
	} else {
		base, err := os.UserConfigDir()
		if err != nil {
			return "", fmt.Errorf("user config directory: %w", err)
		}
		dir = filepath.Join(base, "witherdb", "runtime")
	}
	return filepath.Clean(dir), nil
}

func prepareDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return errors.New("runtime directory must be absolute")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create runtime directory: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("runtime directory must be a real directory, not a symlink")
	}
	return checkPrivate(dir, info)
}

func privateFile(path string) (*os.File, error) {
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return nil, errors.New("runtime file must be a regular file")
		}
		if err := checkPrivate(path, info); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
}

func ownerLock(dir string) (*os.File, bool, error) {
	return fileLock(dir, "owner.lock")
}

func fileLock(dir, name string) (*os.File, bool, error) {
	file, err := privateFile(filepath.Join(dir, name))
	if err != nil {
		return nil, false, err
	}
	acquired, err := tryLock(file)
	if err != nil || !acquired {
		_ = file.Close()
		return nil, acquired, err
	}
	// Never unlink the lock file: another process may already have it open.
	return file, true, nil
}

func bootstrapLock(ctx context.Context, dir string) (*os.File, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		lock, acquired, err := fileLock(dir, "bootstrap.lock")
		if err != nil {
			return nil, err
		}
		if acquired {
			return lock, nil
		}
		if err := pause(ctx); err != nil {
			return nil, err
		}
	}
}

func readInstance(dir string) (instance, error) {
	path := filepath.Join(dir, discoveryName)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return instance{}, ErrNotRunning
	}
	if err != nil {
		return instance{}, err
	}
	if !info.Mode().IsRegular() {
		return instance{}, errors.New("discovery must be a regular file")
	}
	if err := checkPrivate(path, info); err != nil {
		return instance{}, err
	}
	f, err := openDiscovery(path)
	if err != nil {
		return instance{}, err
	}
	defer f.Close()
	var record instance
	data, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || len(data) > 4096 || json.Unmarshal(data, &record) != nil {
		return instance{}, errors.New("invalid witherd discovery file")
	}
	host, port, err := net.SplitHostPort(record.Address)
	n, portErr := strconv.Atoi(port)
	secret, secretErr := hex.DecodeString(record.Secret)
	if err != nil || host != "127.0.0.1" || portErr != nil || n < 1 || n > 65535 || secretErr != nil || len(secret) != 32 {
		return instance{}, errors.New("invalid witherd discovery file")
	}
	return record, nil
}

// Only the owner lock holder can remove a previous publisher's files.
func cleanAbandoned(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if name != discoveryName {
			suffix, temp := strings.CutPrefix(name, ".instance-")
			if !temp || suffix == "" || strings.Trim(suffix, "0123456789") != "" {
				continue
			}
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("unexpected runtime file type: %s", name)
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func publish(dir string, record instance) error {
	f, err := os.CreateTemp(dir, ".instance-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(record)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), filepath.Join(dir, discoveryName))
}

func (record instance) marker() string {
	digest := sha256.Sum256([]byte(record.Secret))
	return hex.EncodeToString(digest[:])
}

func control(ctx context.Context, record instance, method, path string) error {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	transport := &http.Transport{
		Proxy:             nil,
		DialContext:       (&net.Dialer{Timeout: probeTimeout}).DialContext,
		DisableKeepAlives: true,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+record.Address+path, nil)
	if err != nil {
		return errors.New("invalid witherd control request")
	}
	req.Header.Set("Authorization", "Bearer "+record.Secret)
	res, err := client.Do(req)
	if err != nil {
		return ErrNotRunning
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent || res.Header.Get("Witherd-Instance") != record.marker() {
		return ErrNotRunning
	}
	return nil
}

func Status(ctx context.Context, dir string) (string, error) {
	if err := prepareDir(dir); err != nil {
		return "", err
	}
	record, err := readInstance(dir)
	if err != nil {
		return "", err
	}
	// A stale port can belong to an unrelated service after a crash.
	lock, free, err := ownerLock(dir)
	if err != nil {
		return "", err
	}
	if free {
		_ = lock.Close()
		return "", ErrNotRunning
	}
	if err := control(ctx, record, http.MethodGet, "/_witherd/status"); err != nil {
		return "", errors.New("witherd owns the runtime but did not confirm readiness")
	}
	return record.Address, nil
}

// Start serializes launchers separately from the lock held by the daemon.
func Start(ctx context.Context, dir string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, lifecycleTimeout)
	defer cancel()
	if err := prepareDir(dir); err != nil {
		return "", err
	}
	bootstrap, err := bootstrapLock(ctx, dir)
	if err != nil {
		return "", fmt.Errorf("witherd start coordination: %w", err)
	}
	defer bootstrap.Close()
	for {
		if address, err := Status(ctx, dir); err == nil {
			return address, nil
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		owner, acquired, err := ownerLock(dir)
		if err != nil {
			return "", err
		}
		if acquired {
			err = cleanAbandoned(dir)
			_ = owner.Close()
			if err != nil {
				return "", err
			}
			break
		}
		if err := pause(ctx); err != nil {
			return "", fmt.Errorf("witherd owner readiness timed out: %w", err)
		}
	}
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return "", err
	}
	defer null.Close()
	cmd := exec.Command(executable, "daemon", "run")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "WITHERDB_RUNTIME_DIR="+dir)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = null, null, null
	detach(cmd)
	return launch(ctx, dir, cmd)
}

func launch(ctx context.Context, dir string, cmd *exec.Cmd) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("start witherd: %w", err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	tick := time.NewTicker(40 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-done:
			if address, err := Status(ctx, dir); err == nil {
				return address, nil
			}
			return "", errors.New("witherd exited before readiness; use 'witherdb daemon run' for details")
		case <-ctx.Done():
			// Do not release the bootstrap lock while a canceled launch can still become the owner.
			if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
				return "", fmt.Errorf("cancel witherd launch: %w", err)
			}
			select {
			case <-done:
			case <-time.After(probeTimeout):
				return "", fmt.Errorf("witherd exit not confirmed: %w", ctx.Err())
			}
			return "", fmt.Errorf("witherd readiness: %w", ctx.Err())
		case <-tick.C:
			if address, err := Status(ctx, dir); err == nil {
				return address, nil
			}
		}
	}
}

func Stop(ctx context.Context, dir string) error {
	ctx, cancel := context.WithTimeout(ctx, lifecycleTimeout)
	defer cancel()
	if err := prepareDir(dir); err != nil {
		return err
	}
	// A child can exist before it acquires the owner lock.
	bootstrap, err := bootstrapLock(ctx, dir)
	if err != nil {
		return fmt.Errorf("witherd stop coordination: %w", err)
	}
	defer bootstrap.Close()
	var stoppingSecret string
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		lock, acquired, err := ownerLock(dir)
		if err != nil {
			return err
		}
		if acquired {
			defer lock.Close()
			return cleanAbandoned(dir)
		}
		record, err := readInstance(dir)
		if err == nil {
			if stoppingSecret != "" && record.Secret != stoppingSecret {
				return nil
			}
			stoppingSecret = record.Secret
			_ = control(ctx, record, http.MethodPost, "/_witherd/stop")
		}
		if err := pause(ctx); err != nil {
			return fmt.Errorf("witherd stop timed out: %w", err)
		}
	}
}

func pause(ctx context.Context) error {
	timer := time.NewTimer(40 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func Run(ctx context.Context, dir string) error {
	if err := prepareDir(dir); err != nil {
		return err
	}
	lock, acquired, err := ownerLock(dir)
	if err != nil {
		return err
	}
	if !acquired {
		return ErrAlreadyRunning
	}
	defer lock.Close()
	if err := cleanAbandoned(dir); err != nil {
		return err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return err
	}
	record := instance{Address: listener.Addr().String(), Secret: hex.EncodeToString(secret)}
	api := httpapi.NewDaemonAPI(record.Secret)
	closeRuntime := attach(ctx, api, os.Getenv("WITHERDB_DATABASE_URL"), dir)
	defer closeRuntime()
	stop := make(chan struct{}, 1)
	mux := http.NewServeMux()
	protected := func(w http.ResponseWriter, r *http.Request) bool {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+record.Secret)) != 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return false
		}
		w.Header().Set("Witherd-Instance", record.marker())
		return true
	}
	mux.HandleFunc("GET /_witherd/status", func(w http.ResponseWriter, r *http.Request) {
		if protected(w, r) {
			w.WriteHeader(http.StatusNoContent)
		}
	})
	mux.HandleFunc("POST /_witherd/stop", func(w http.ResponseWriter, r *http.Request) {
		if protected(w, r) {
			w.WriteHeader(http.StatusNoContent)
			select {
			case stop <- struct{}{}:
			default:
			}
		}
	})
	mux.HandleFunc("GET /_witherd/stats", func(w http.ResponseWriter, r *http.Request) {
		if !protected(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(api.Stats())
	})
	handler := api.Handler()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/agent" && !protected(w, r) {
			return
		}
		handler.ServeHTTP(w, r)
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 2 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
	if err := publish(dir, record); err != nil {
		return err
	}
	defer func() {
		if current, err := readInstance(dir); err == nil && current.Secret == record.Secret {
			_ = os.Remove(filepath.Join(dir, discoveryName))
		}
	}()
	result := make(chan error, 1)
	go func() { result <- server.Serve(listener) }()
	select {
	case <-ctx.Done():
	case <-stop:
	case err := <-result:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		_ = server.Close()
		return err
	}
	return nil
}
