// Package service 管理当前用户的 systemd 单元,不操作系统级服务。
package service

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/taliove/proxyhub/internal/config"
)

const (
	unitName = "proxyhub.service"
	marker   = "# Managed by proxyhub service install\n"
	usage    = "用法: proxyhub service install [--data-dir DIR | --config FILE] [--port N] [--dry-run]\n      proxyhub service start|stop|restart|status|uninstall"
)

type manager struct {
	goos      string
	out       io.Writer
	systemctl func(...string) error
}

// Run 接收 service 之后的参数。只有 install --dry-run 可在非 Linux 上使用。
func Run(args []string, out io.Writer) error {
	m := manager{goos: runtime.GOOS, out: out, systemctl: func(args ...string) error {
		cmd := exec.Command("systemctl", args...)
		cmd.Stdout, cmd.Stderr = out, out
		return cmd.Run()
	}}
	return m.run(args)
}

func (m manager) ctl(args ...string) error {
	if err := m.systemctl(append([]string{"--user"}, args...)...); err != nil {
		return fmt.Errorf("systemctl --user %s 失败（需要 systemd 用户会话）: %w", strings.Join(args, " "), err)
	}
	return nil
}

func (m manager) run(args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	op := args[0]
	if op == "install" {
		return m.install(args[1:])
	}
	if len(args) != 1 {
		return errors.New(usage)
	}
	switch op {
	case "start", "stop", "restart", "status", "uninstall":
	default:
		return errors.New(usage)
	}
	path, err := m.unitPath()
	if err != nil {
		return err
	}
	if err := checkManaged(path); err != nil {
		return err
	}
	switch op {
	case "uninstall":
		if err := m.ctl("disable", "--now", unitName); err != nil {
			return err
		}
		// 停服可能耗时较长,删除前重新确认文件归属。
		if err := checkManaged(path); err != nil {
			return err
		}
		if err := os.Remove(path); err != nil {
			return err
		}
		return m.ctl("daemon-reload")
	case "status":
		return m.ctl("--no-pager", op, unitName)
	default:
		return m.ctl(op, unitName)
	}
}

func (m manager) install(args []string) error {
	fs := flag.NewFlagSet("proxyhub service install", flag.ContinueOnError)
	fs.SetOutput(m.out)
	var opts config.RuntimeOptions
	opts.Bind(fs, true)
	dry := fs.Bool("dry-run", false, "仅预览用户服务单元，不写文件或调用 systemctl")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return errors.New(usage)
	}
	workDir, argv, err := opts.ServiceArgs()
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if !filepath.IsAbs(exe) || !filepath.IsAbs(workDir) {
		return errors.New("服务可执行文件和工作目录必须使用绝对路径")
	}
	unit, err := renderUnit(exe, workDir, argv)
	if err != nil {
		return err
	}
	if *dry {
		_, err = io.WriteString(m.out, unit)
		return err
	}
	path, err := m.unitPath()
	if err != nil {
		return err
	}
	if err := writeUnit(path, unit); err != nil {
		return err
	}
	if err := m.ctl("daemon-reload"); err != nil {
		return err
	}
	return m.ctl("enable", unitName)
}

func (m manager) unitPath() (string, error) {
	if m.goos != "linux" {
		return "", errors.New("用户服务仅支持 Linux systemd；可用 service install --dry-run 预览")
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(dir) {
		return "", errors.New("用户配置目录必须为绝对路径")
	}
	return filepath.Join(dir, "systemd", "user", unitName), nil
}

func checkManaged(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("拒绝操作符号链接或非普通文件: %s", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	header, err := io.ReadAll(io.LimitReader(f, int64(len(marker))))
	if err != nil {
		return err
	}
	if string(header) != marker {
		return fmt.Errorf("拒绝操作非 ProxyHub 管理的单元: %s", path)
	}
	return nil
}

func writeUnit(path, unit string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".proxyhub-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(unit)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	// 首装不覆盖并发创建的同名单元；重装仅原子替换带管理标记的文件。
	if err := checkManaged(path); errors.Is(err, os.ErrNotExist) {
		return os.Link(f.Name(), path)
	} else if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func renderUnit(exe, workDir string, args []string) (string, error) {
	for _, s := range append([]string{exe, workDir}, args...) {
		if !utf8.ValidString(s) || strings.IndexFunc(s, unicode.IsControl) >= 0 {
			return "", errors.New("systemd 路径和参数必须为 UTF-8 且不能包含换行等控制字符")
		}
	}
	// WorkingDirectory 是整行路径,不加引号。尾随空格或反斜杠不能落在行末。
	if strings.HasSuffix(workDir, " ") || strings.HasSuffix(workDir, `\`) {
		workDir += "/."
	}
	workDir = strings.ReplaceAll(workDir, "%", "%%")
	// systemd 对首个词去引号后解析前缀。把禁止 $ 展开的 : 与路径一起引用。
	escape := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`)
	words := append([]string{":" + exe}, args...)
	for i, word := range words {
		words[i] = `"` + escape.Replace(word) + `"`
	}
	return marker + fmt.Sprintf(`[Unit]
Description=ProxyHub

[Service]
Type=simple
UMask=0077
NoNewPrivileges=yes
WorkingDirectory=%s
ExecStart=%s
Restart=on-failure
RestartSec=5s

[Install]
WantedBy=default.target
`, workDir, strings.Join(words, " ")), nil
}
