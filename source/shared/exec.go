package shared

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const DefaultCommandTimeout = 5 * time.Minute

// CommandExecutor runs an external command with optional stdin and returns trimmed stdout/stderr.
type CommandExecutor func(ctx context.Context, dir, stdin, name string, args ...string) (string, string, error)

var (
	commandExecutorMu     sync.RWMutex
	commandExecutor       CommandExecutor = defaultRunCommand
	customCommandExecutor bool
)

// SetCommandExecutor overrides the external command executor (used by unit tests) and returns a restore func.
func SetCommandExecutor(fn CommandExecutor) func() {
	commandExecutorMu.Lock()
	prev := commandExecutor
	prevCustom := customCommandExecutor
	if fn == nil {
		commandExecutor = defaultRunCommand
		customCommandExecutor = false
	} else {
		commandExecutor = fn
		customCommandExecutor = true
	}
	commandExecutorMu.Unlock()
	return func() {
		commandExecutorMu.Lock()
		commandExecutor = prev
		customCommandExecutor = prevCustom
		commandExecutorMu.Unlock()
	}
}

// HasCustomCommandExecutor reports whether a non-default CommandExecutor has been installed via SetCommandExecutor.
func HasCustomCommandExecutor() bool {
	commandExecutorMu.RLock()
	custom := customCommandExecutor
	commandExecutorMu.RUnlock()
	return custom
}

func defaultRunCommand(ctx context.Context, dir, stdin, name string, args ...string) (string, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		ctx, cancel = context.WithTimeout(ctx, DefaultCommandTimeout)
		defer cancel()
	}

	cmd := exec.CommandContext(ctx, name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	err := cmd.Run()
	stdout := strings.TrimSpace(stdoutBuf.String())
	stderr := strings.TrimSpace(stderrBuf.String())
	if err != nil {
		detail := stderr
		if detail == "" {
			detail = stdout
		}
		if detail == "" {
			detail = err.Error()
		}
		return stdout, stderr, fmt.Errorf("command %s %s failed: %s", name, strings.Join(args, " "), detail)
	}
	return stdout, stderr, nil
}

// RunCommand executes an external command and returns trimmed stdout, stderr, and any error.
func RunCommand(ctx context.Context, dir, name string, args ...string) (string, string, error) {
	return RunCommandWithStdin(ctx, dir, "", name, args...)
}

// RunCommandWithStdin executes an external command feeding stdin when non-empty.
// Read-only `gh` queries automatically retry up to 2 times on transient network/TLS errors.
func RunCommandWithStdin(ctx context.Context, dir, stdin, name string, args ...string) (string, string, error) {
	commandExecutorMu.RLock()
	fn := commandExecutor
	commandExecutorMu.RUnlock()

	maxAttempts := 1
	if stdin == "" && isRetryableGHRead(name, args) {
		maxAttempts = 3
	}

	var (
		stdout string
		stderr string
		err    error
	)
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			delay := time.Duration(attempt) * 350 * time.Millisecond
			if ctx != nil {
				select {
				case <-ctx.Done():
					return stdout, stderr, err
				case <-time.After(delay):
				}
			} else {
				time.Sleep(delay)
			}
		}
		stdout, stderr, err = fn(ctx, dir, stdin, name, args...)
		if err == nil || !isTransientNetworkError(err) || (ctx != nil && ctx.Err() != nil) {
			return stdout, stderr, err
		}
	}
	return stdout, stderr, err
}

func isRetryableGHRead(name string, args []string) bool {
	if !strings.EqualFold(name, "gh") || len(args) < 2 {
		return false
	}
	sub1, sub2 := strings.ToLower(args[0]), strings.ToLower(args[1])
	switch sub1 {
	case "issue":
		return sub2 == "view" || sub2 == "list"
	case "pr":
		return sub2 == "view" || sub2 == "list" || sub2 == "checks" || sub2 == "diff"
	case "project":
		return sub2 == "view" || sub2 == "field-list" || sub2 == "item-list"
	case "auth":
		return sub2 == "status"
	default:
		return false
	}
}

func isTransientNetworkError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{
		"tls handshake timeout",
		"i/o timeout",
		"connection reset by peer",
		"unexpected eof",
		": eof",
		"http 502",
		"http 503",
		"http 504",
		"bad gateway",
		"service unavailable",
		"gateway timeout",
		"temporary failure in name resolution",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

// RunJSON executes an external command and decodes its JSON stdout into T.
func RunJSON[T any](ctx context.Context, dir, name string, args ...string) (T, error) {
	var zero T
	stdout, _, err := RunCommand(ctx, dir, name, args...)
	if err != nil {
		return zero, err
	}
	var out T
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		return zero, fmt.Errorf("failed to parse JSON output from %s %s: %w", name, strings.Join(args, " "), err)
	}
	return out, nil
}

// RunWithConcurrency executes fn on items with a bounded worker pool, preserving output order.
func RunWithConcurrency[T any, R any](items []T, limit int, fn func(T) R) []R {
	if limit <= 0 {
		limit = 1
	}
	results := make([]R, len(items))
	if len(items) == 0 {
		return results
	}
	if limit > len(items) {
		limit = len(items)
	}

	jobs := make(chan int, len(items))
	for i := range items {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	wg.Add(limit)
	for w := 0; w < limit; w++ {
		go func() {
			defer wg.Done()
			for idx := range jobs {
				results[idx] = fn(items[idx])
			}
		}()
	}
	wg.Wait()
	return results
}

// WriteJSON marshals v as indented JSON and writes it to w (defaulting to os.Stdout).
func WriteJSON(w io.Writer, v any) error {
	if w == nil {
		w = os.Stdout
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(b))
	return err
}

// PrintJSON marshals v as indented JSON and prints it to stdout.
func PrintJSON(v any) error {
	return WriteJSON(os.Stdout, v)
}
