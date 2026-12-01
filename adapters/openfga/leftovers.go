package openfga

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

// The executor kills a worker with SIGKILL, which no cleanup code survives,
// and the Docker daemon keeps the worker's container running. So every
// container names its owner process, and any later start or close removes the
// containers whose owner is gone. Containers of live workers are left alone.

// ownerID identifies a process for as long as the host is up: pids are reused,
// a pid with its start time is not. The host name keeps processes of another
// machine on the same Docker engine apart.
func ownerID(pid int) (string, error) {
	started, err := processStart(pid)
	if err != nil {
		return "", err
	}
	host, err := os.Hostname()
	if err != nil {
		return "", fmt.Errorf("openfga: %w", err)
	}
	return fmt.Sprintf("%s/%d/%s", host, pid, started), nil
}

// processStart is the process's start time as ps prints it, without spaces.
func processStart(pid int) (string, error) {
	cmd := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid))
	cmd.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC") // one form in every worker
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("openfga: start time of process %d: %w", pid, err)
	}
	return strings.Join(strings.Fields(string(out)), "-"), nil
}

// ownerGone reports whether the owner is certainly dead. Whatever cannot be
// decided (another host, a foreign label) counts as alive.
func ownerGone(owner string) bool {
	host, rest, ok := strings.Cut(owner, "/")
	pidText, started, ok2 := strings.Cut(rest, "/")
	pid, err := strconv.Atoi(pidText)
	if self, herr := os.Hostname(); !ok || !ok2 || err != nil || pid <= 0 || herr != nil || host != self {
		return false
	}
	if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		return true
	}
	now, err := processStart(pid)
	return err == nil && now != started // the pid belongs to another process by now
}

// RemoveLeftovers removes this adapter's containers whose owner process no
// longer exists, running or not. Start and Close call it; the executor may
// also call it after killing a worker.
func RemoveLeftovers(ctx context.Context) error {
	out, err := docker(ctx, "ps", "--all", "--filter", "label="+adapterLabel, "--format", `{{.ID}} {{.Label "`+ownerLabel+`"}}`)
	if err != nil {
		return err
	}
	var errs []error
	for line := range strings.Lines(out) {
		id, owner, _ := strings.Cut(strings.TrimSpace(line), " ")
		if id != "" && ownerGone(owner) {
			errs = append(errs, removeContainer(ctx, id))
		}
	}
	return errors.Join(errs...)
}

// removeContainer is idempotent: two workers may sweep at once.
func removeContainer(ctx context.Context, id string) error {
	_, err := docker(ctx, "rm", "--force", "--volumes", id)
	if err != nil && (strings.Contains(err.Error(), "No such container") || strings.Contains(err.Error(), "already in progress")) {
		return nil
	}
	return err
}
