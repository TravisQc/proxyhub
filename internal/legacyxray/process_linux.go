//go:build linux

package legacyxray

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

type linuxProcess struct{ pid, fd int }

func openProcess(pid int) (processHandle, error) {
	fd, err := unix.PidfdOpen(pid, 0)
	if errors.Is(err, unix.ESRCH) {
		return nil, os.ErrNotExist
	}
	if err != nil {
		return nil, err
	}
	return &linuxProcess{pid, fd}, nil
}

func (p *linuxProcess) Identity() (processIdentity, error) {
	base := filepath.Join("/proc", strconv.Itoa(p.pid))
	token, err := linuxStartToken(base)
	if err != nil {
		return processIdentity{}, err
	}
	executable, err := os.Readlink(filepath.Join(base, "exe"))
	if err != nil {
		return processIdentity{}, err
	}
	info, err := os.Stat(filepath.Join(base, "exe"))
	if err != nil {
		return processIdentity{}, err
	}
	cmdline, err := os.ReadFile(filepath.Join(base, "cmdline"))
	if err != nil {
		return processIdentity{}, err
	}
	after, err := linuxStartToken(base)
	if err != nil || token != after {
		return processIdentity{}, errors.New("process identity changed during inspection")
	}
	if err := unix.PidfdSendSignal(p.fd, 0, nil, 0); err != nil {
		return processIdentity{}, errors.New("process handle no longer matches inspected PID")
	}
	return processIdentity{Executable: executable, Arguments: strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00"), StartToken: token, ExecutableInfo: info}, nil
}

func linuxStartToken(base string) (string, error) {
	data, err := os.ReadFile(filepath.Join(base, "stat"))
	if err != nil {
		return "", err
	}
	end := strings.LastIndex(string(data), ")")
	if end < 0 {
		return "", errors.New("invalid process stat")
	}
	fields := strings.Fields(string(data[end+1:]))
	if len(fields) < 20 {
		return "", errors.New("missing process creation identity")
	}
	return fields[19], nil
}

func (p *linuxProcess) Terminate(expected processIdentity) error {
	actual, err := p.Identity()
	if err != nil {
		return err
	}
	if !sameProcessIdentity(expected, actual) {
		return errors.New("process identity changed before termination")
	}
	if err := unix.PidfdSendSignal(p.fd, unix.SIGTERM, nil, 0); err != nil {
		if errors.Is(err, unix.ESRCH) {
			return os.ErrNotExist
		}
		return err
	}
	return nil
}

func (p *linuxProcess) Wait(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		fds := []unix.PollFd{{Fd: int32(p.fd), Events: unix.POLLIN}}
		n, err := unix.Poll(fds, 100)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return fmt.Errorf("wait for process handle: %w", err)
		}
		if n > 0 {
			return nil
		}
	}
}

func (p *linuxProcess) Close() error { return unix.Close(p.fd) }
