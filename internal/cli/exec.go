package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/beastgotfried/witherdb/internal/hooks"
)

const callTimeout = time.Second

func boundedCall(ctx context.Context, operation string, request map[string]any, call func(context.Context, string, json.RawMessage) (any, error)) (any, error) {
	if call == nil {
		return nil, errors.New("witherDB operation caller is unavailable")
	}
	data, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	type result struct {
		value any
		err   error
	}
	done := make(chan result, 1)
	go func() {
		value, err := call(ctx, operation, data)
		done <- result{value, err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case result := <-done:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return result.value, result.err
	}
}

func check(ctx context.Context, request map[string]any, call func(context.Context, string, json.RawMessage) (any, error)) hooks.Response {
	unavailable := hooks.Response{Decision: hooks.Allow, Degraded: true, Reason: "GATE_UNAVAILABLE"}
	result, err := boundedCall(ctx, "check_action", request, call)
	if err != nil {
		return unavailable
	}
	data, err := json.Marshal(result)
	if err != nil {
		return unavailable
	}
	response, err := hooks.ParseResponse(data)
	if err != nil {
		return unavailable
	}
	return response
}

func execute(ctx context.Context, argv []string, in io.Reader, out io.Writer, request map[string]any, call func(context.Context, string, json.RawMessage) (any, error)) error {
	action, err := json.Marshal(argv)
	if err != nil {
		return err
	}
	request["action"] = string(action)
	request["kind"] = "CMD"
	request["source"] = "exec"
	var id [16]byte
	if _, err := rand.Read(id[:]); err == nil {
		request["event_id"] = hex.EncodeToString(id[:])
	}
	response := check(ctx, request, call)
	if response.Decision != hooks.Allow || response.Degraded {
		_ = json.NewEncoder(os.Stderr).Encode(response)
	}
	if response.Decision == hooks.HardBlock {
		return ErrBlocked
	}
	child := exec.CommandContext(ctx, argv[0], argv[1:]...)
	child.Stdin, child.Stdout, child.Stderr = in, out, os.Stderr
	if err := child.Start(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("could not start child command")
	}
	runErr := child.Wait()
	code := child.ProcessState.ExitCode()
	if status, ok := child.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		code = 128 + int(status.Signal())
	}
	if code >= 0 {
		delete(request, "override_reason")
		request["exit_code"] = code
		if _, err := boundedCall(context.WithoutCancel(ctx), "record", request, call); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, "witherDB: result recording unavailable")
		}
	}
	if code != 0 {
		return &ExitError{Code: code}
	}
	if runErr != nil {
		return errors.New("child command I/O failed")
	}
	return nil
}
