// Package instance guards a running server against accidental duplicate startup.
package instance

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// Lock 在打开业务库前锁定实际文件,别名和硬链接也不能启动第二个实例。
// 本地 Linux 的 flock 与 SQLite 的 fcntl 记录锁独立,不会阻止在线备份。
func Lock(path string) (func(), error) {
	path, _, _ = strings.Cut(path, "?")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|unix.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("数据库必须是普通文件: %s", path)
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, fmt.Errorf("数据库已被其他 ProxyHub 实例使用: %s", path)
		}
		return nil, fmt.Errorf("无法锁定数据库: %w", err)
	}
	return func() { f.Close() }, nil
}
