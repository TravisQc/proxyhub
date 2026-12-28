// Package backup 在独立的本地目录保存未加密的 SQLite 快照。每个库应使用不同目录。
package backup

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const dailyLayout = "proxyhub-auto-2006-01-02.db"

// Create 创建一份不参与轮换的手动快照。
func Create(ctx context.Context, dbPath, dir string) (string, error) {
	name := time.Now().UTC().Format("proxyhub-manual-20060102T150405Z-") + rand.Text() + ".db"
	return snapshot(ctx, dbPath, dir, name, 0)
}

// Daily 每个 UTC 日只发布一次,重复调用返回空路径。轮换出错时仍返回已发布的路径。
func Daily(ctx context.Context, dbPath, dir string, keep int) (string, error) {
	if keep < 1 || keep > 365 {
		return "", errors.New("backup: keep must be between 1 and 365")
	}
	return snapshot(ctx, dbPath, dir, time.Now().UTC().Format(dailyLayout), keep)
}

func snapshot(ctx context.Context, dbPath, dir, name string, keep int) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// 传给 VACUUM 的目标使用绝对路径,避免相对文件名被解释成 file: URI。
	abs, err := filepath.Abs(dir)
	if dir == "" || err != nil || os.MkdirAll(abs, 0o700) != nil {
		return "", errors.New("backup: cannot create directory")
	}
	dir = abs
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || (runtime.GOOS != "windows" && info.Mode().Perm()&0o022 != 0) {
		return "", errors.New("backup: need a non-symlink directory not writable by others")
	}
	dst := filepath.Join(dir, name)
	if keep > 0 && dailyExists(dst) {
		return "", nil
	}
	source, err := os.Stat(dbPath)
	if err != nil || !source.Mode().IsRegular() || source.Size() == 0 {
		return "", errors.New("backup: missing, inaccessible or empty source database")
	}
	// 隔离 SQLite 可能生成的伴随文件。临时文件与最终目标位于同一文件系统。
	stage, err := os.MkdirTemp(dir, ".proxyhub-")
	if err != nil {
		return "", errors.New("backup: cannot create staging directory")
	}
	defer os.RemoveAll(stage)
	f, err := os.CreateTemp(stage, "snapshot-")
	if err != nil || f.Close() != nil {
		return "", errors.New("backup: cannot create staging file")
	}
	err = vacuum(ctx, dbPath, f.Name())
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", err
	}
	// Link 原子发布,不会像 Rename 一样覆盖同名文件或符号链接。
	if err := os.Link(f.Name(), dst); err != nil {
		if keep > 0 && errors.Is(err, os.ErrExist) && dailyExists(dst) {
			return "", nil
		}
		return "", errors.New("backup: cannot publish snapshot without overwriting")
	}
	if keep > 0 {
		return dst, rotate(dir, name, keep, source)
	}
	return dst, nil
}

func dailyExists(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

// 只读 URI 防止 SQLite 自动建库;不能对在线源库设置 immutable,否则会忽略 WAL。
func readOnly(path string) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	u := url.URL{
		Scheme:   "file",
		Path:     "/" + strings.TrimPrefix(filepath.ToSlash(abs), "/"),
		RawQuery: "mode=ro&_pragma=busy_timeout(5000)",
	}
	return sql.Open("sqlite", u.String())
}

func vacuum(ctx context.Context, src, dst string) error {
	db, err := readOnly(src)
	if err != nil {
		return errors.New("backup: cannot open source database")
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, dst); err != nil {
		return errors.New("backup: SQLite snapshot failed")
	}
	copyDB, err := readOnly(dst)
	if err != nil {
		return errors.New("backup: cannot open snapshot")
	}
	defer copyDB.Close()
	var result string
	if err := copyDB.QueryRowContext(ctx, `PRAGMA quick_check(1)`).Scan(&result); err != nil || result != "ok" {
		return errors.New("backup: snapshot verification failed")
	}
	return nil
}

func rotate(dir, today string, keep int, source os.FileInfo) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return errors.New("backup: cannot list snapshots")
	}
	// ReadDir 已按文件名升序排列。只处理今天之前的有效日期,今天已占一份。
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		if _, err := time.Parse(dailyLayout, e.Name()); err != nil || e.Name() >= today || !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return errors.New("backup: cannot inspect old snapshot")
		}
		if os.SameFile(source, info) {
			continue
		}
		keep--
		if keep <= 0 && os.Remove(filepath.Join(dir, e.Name())) != nil {
			return errors.New("backup: cannot remove old snapshot")
		}
	}
	return nil
}
