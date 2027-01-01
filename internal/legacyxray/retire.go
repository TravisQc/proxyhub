// Package legacyxray safely retires the removed per-user Xray processes.
package legacyxray

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/taliove/proxyhub/internal/store"
)

type RetirementStore interface {
	ListLegacyXrayRetirements() ([]store.LegacyXrayRetirement, error)
	DeleteLegacyXrayRetirement(int64) error
}

type Config struct {
	Store       RetirementStore
	WorkDir     string
	XrayBin     string
	Logger      *slog.Logger
	openProcess func(int) (processHandle, error)
}

type processIdentity struct {
	Executable     string
	Arguments      []string
	StartToken     string
	ExecutableInfo os.FileInfo
}

type processHandle interface {
	Identity() (processIdentity, error)
	Terminate(processIdentity) error
	Wait(context.Context) error
	Close() error
}

// Run acknowledges only verified retirements. Uncertain identities and paths
// remain in the database for a safe retry or explicit operator repair.
func Run(ctx context.Context, cfg Config) error {
	if cfg.Store == nil || cfg.WorkDir == "" {
		return errors.New("legacyxray: store and managed work directory required")
	}
	rows, err := cfg.Store.ListLegacyXrayRetirements()
	if err != nil || len(rows) == 0 {
		return err
	}
	if cfg.openProcess == nil {
		cfg.openProcess = openProcess
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	root, err := filepath.Abs(cfg.WorkDir)
	if err != nil {
		return err
	}
	cfg.WorkDir = filepath.Clean(root)
	var failures []error
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		if err := retireOne(ctx, cfg, row); err != nil {
			cfg.Logger.Warn("legacy Xray retirement pending", "user_id", row.UserID, "error", err)
			failures = append(failures, fmt.Errorf("legacy Xray user %d: %w", row.UserID, err))
		}
	}
	return errors.Join(failures...)
}

func retireOne(ctx context.Context, cfg Config, row store.LegacyXrayRetirement) error {
	path, err := retirementConfigPath(cfg.WorkDir, row)
	if err != nil {
		return err
	}
	dir, err := openRetirementDirectory(cfg.WorkDir, row.UserID)
	if err != nil {
		return err
	}
	if dir != nil {
		defer dir.Close()
	}
	if err := validateRetirementFiles(dir, row.Port); err != nil {
		return err
	}
	if row.PID > 0 {
		if err := retireProcess(ctx, cfg, row.PID, path); err != nil {
			return err
		}
	}
	if err := removeRetirementFiles(dir); err != nil {
		return err
	}
	if err := removeEmptyRetirementDirectory(cfg.WorkDir, row.UserID, dir); err != nil {
		return err
	}
	return cfg.Store.DeleteLegacyXrayRetirement(row.UserID)
}

func retirementConfigPath(root string, row store.LegacyXrayRetirement) (string, error) {
	if row.UserID <= 0 || filepath.Base(root) != "xray" {
		return "", errors.New("invalid managed Xray directory or user")
	}
	expected := filepath.Join(root, strconv.FormatInt(row.UserID, 10), "xray_config.json")
	stored, err := filepath.Abs(row.ConfigPath)
	if err != nil || row.ConfigPath == "" || !samePath(expected, stored) {
		return "", errors.New("config path does not match the managed user directory")
	}
	return expected, nil
}

func retireProcess(ctx context.Context, cfg Config, pid int, configPath string) error {
	process, err := cfg.openProcess(pid)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open process identity: %w", err)
	}
	defer process.Close()
	identity, err := process.Identity()
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read process identity: %w", err)
	}
	if err := verifyProcessIdentity(cfg.XrayBin, configPath, identity); err != nil {
		return err
	}
	if err := process.Terminate(identity); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("terminate verified process: %w", err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return process.Wait(waitCtx)
}

func verifyProcessIdentity(binary, configPath string, identity processIdentity) error {
	if binary == "" {
		binary = "xray"
	}
	executable, err := exec.LookPath(binary)
	if err != nil {
		return errors.New("cannot locate the configured Xray executable")
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		return err
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return err
	}
	expectedInfo, err := os.Stat(executable)
	if err != nil {
		return err
	}
	if identity.StartToken == "" || !samePath(executable, identity.Executable) || identity.ExecutableInfo == nil || !os.SameFile(expectedInfo, identity.ExecutableInfo) {
		return errors.New("process executable or creation identity does not match Xray")
	}
	args := identity.Arguments
	if len(args) != 3 || args[1] != "-c" || !filepath.IsAbs(args[2]) || !samePath(filepath.Clean(args[2]), configPath) {
		return errors.New("process command line does not name the exact managed config")
	}
	return nil
}

func sameProcessIdentity(a, b processIdentity) bool {
	return a.StartToken != "" && a.StartToken == b.StartToken && samePath(a.Executable, b.Executable) && reflect.DeepEqual(a.Arguments, b.Arguments) && a.ExecutableInfo != nil && b.ExecutableInfo != nil && os.SameFile(a.ExecutableInfo, b.ExecutableInfo)
}

func samePath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
	}
	return filepath.Clean(a) == filepath.Clean(b)
}
