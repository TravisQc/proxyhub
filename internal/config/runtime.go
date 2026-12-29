package config

import (
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

//go:embed default.yaml
var defaultYAML []byte

// RuntimeOptions 由服务入口、维护命令和 systemd 安装共用。零值表示自动选择。
type RuntimeOptions struct {
	ConfigPath string
	DataDir    string
	Port       int
}

func (o *RuntimeOptions) Bind(fs *flag.FlagSet, allowPort bool) {
	pathFlag := func(name, usage string, dest *string) {
		fs.Func(name, usage, func(v string) error {
			if strings.TrimSpace(v) == "" {
				return errors.New("路径不能为空")
			}
			*dest = v
			return nil
		})
	}
	pathFlag("config", "使用现有配置文件（与 --data-dir 互斥）", &o.ConfigPath)
	pathFlag("data-dir", "运行目录，默认是可执行文件旁的 var", &o.DataDir)
	if allowPort {
		fs.Func("port", "仅本次启动覆盖监听端口（1–65535）", func(v string) error {
			p, err := strconv.Atoi(v)
			if err != nil || p < 1 || p > 65535 {
				return errors.New("端口必须为 1–65535 的整数")
			}
			o.Port = p
			return nil
		})
	}
}

type location struct {
	path     string
	workDir  string // 旧配置的相对路径基准;也是 systemd 的 WorkingDirectory
	portable bool
}

func absolute(base, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(base, path)
}

func (o RuntimeOptions) resolve() (location, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return location{}, err
	}
	exe, err := os.Executable()
	if err != nil {
		return location{}, err
	}
	return o.locate(filepath.Dir(exe), cwd)
}

func (o RuntimeOptions) locate(bin, cwd string) (location, error) {
	if o.Port < 0 || o.Port > 65535 {
		return location{}, errors.New("无效端口")
	}
	if o.ConfigPath != "" {
		if o.DataDir != "" {
			return location{}, errors.New("--config 与 --data-dir 不能同时使用")
		}
		return location{path: absolute(cwd, o.ConfigPath), workDir: cwd}, nil
	}
	if o.DataDir != "" {
		dir := absolute(cwd, o.DataDir)
		if strings.Contains(dir, "?") {
			return location{}, errors.New("--data-dir 不能包含 SQLite 参数分隔符 ?")
		}
		return location{path: filepath.Join(dir, "config.yaml"), workDir: bin, portable: true}, nil
	}
	portable := location{path: filepath.Join(bin, "var", "config.yaml"), workDir: bin, portable: true}
	// 不因权限错误、损坏配置或多个配置并存而静默切换数据库。
	var found location
	for _, candidate := range []location{
		{path: filepath.Join(cwd, "config.yaml"), workDir: cwd},
		{path: filepath.Join(bin, "config.yaml"), workDir: bin},
		portable,
	} {
		if candidate.path == found.path {
			continue
		}
		if _, err := os.Lstat(candidate.path); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return location{}, err
		}
		if found.path != "" {
			return location{}, fmt.Errorf("发现多个配置：%s 和 %s，请用 --config 或 --data-dir 指定", found.path, candidate.path)
		}
		found = candidate
	}
	if found.path != "" {
		return found, nil
	}
	return portable, nil
}

// ServiceArgs 固定安装时的路径选择,服务重启不再依赖调用 systemctl 时所在的目录。
func (o RuntimeOptions) ServiceArgs() (string, []string, error) {
	loc, err := o.resolve()
	if err != nil {
		return "", nil, err
	}
	args := []string{"--config", loc.path}
	if loc.portable {
		args = []string{"--data-dir", filepath.Dir(loc.path)}
	} else if info, err := os.Stat(loc.path); err != nil {
		return "", nil, err
	} else if !info.Mode().IsRegular() {
		return "", nil, errors.New("--config 必须指向已有的普通文件")
	}
	if o.Port != 0 {
		args = append(args, "--port", strconv.Itoa(o.Port))
	}
	return loc.workDir, args, nil
}

type Runtime struct {
	*Config
	ConfigPath string
}

// Load 只有启动与 init 允许生成便携配置。显式 --config 缺失时始终报错。
func (o RuntimeOptions) Load(create bool) (*Runtime, error) {
	loc, err := o.resolve()
	if err != nil {
		return nil, err
	}
	if create && loc.portable {
		if err := ensureConfig(loc.path); err != nil {
			return nil, fmt.Errorf("初始化 %s 失败，请使用 --data-dir 指定可写目录: %w", loc.path, err)
		}
	}
	cfg, err := Load(loc.path)
	if err != nil {
		return nil, err
	}
	if o.Port != 0 {
		cfg.Server.Port = o.Port
	}
	base := loc.workDir
	if loc.portable {
		base = filepath.Dir(loc.path)
	}
	cfg.Storage.Path = absolute(base, cfg.Storage.Path)
	cfg.Backup.Dir = absolute(base, cfg.Backup.Dir)
	if loc.portable && strings.Contains(cfg.Storage.Path, "?") {
		return nil, errors.New("单文件模式数据库路径不能包含 SQLite 参数分隔符 ?")
	}
	if create && loc.portable {
		if err := os.MkdirAll(filepath.Dir(cfg.Storage.Path), 0700); err != nil {
			return nil, fmt.Errorf("创建数据库目录: %w", err)
		}
	}
	return &Runtime{Config: cfg, ConfigPath: loc.path}, nil
}

// 同目录写完再以硬链接发布。不截断旧配置,并发启动也不会读到半份 YAML。
func ensureConfig(path string) error {
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".config-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(defaultYAML)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := os.Link(f.Name(), path); !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}
