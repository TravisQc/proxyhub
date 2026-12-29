package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/taliove/proxyhub/internal/backup"
	"github.com/taliove/proxyhub/internal/config"
	"github.com/taliove/proxyhub/internal/store"
)

func runBackup(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	var opts config.RuntimeOptions
	opts.Bind(fs, false)
	dir := fs.String("output-dir", "", "未加密 SQLite 快照目录（默认使用 backup.dir）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("用法: proxyhub backup [--output-dir DIR] [--data-dir DIR | --config FILE]")
	}
	rt, err := opts.Load(false)
	if err != nil {
		return err
	}
	if *dir == "" {
		*dir = rt.Backup.Dir
	}
	path, err := backup.Create(context.Background(), rt.Storage.Path, *dir)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, path)
	return err
}

// 启动和每小时检查一次,只备份已初始化的数据库。UTC 日去重由 backup.Daily 完成。
func runBackups(ctx context.Context, st *store.Store, cfg *config.Config, logger *slog.Logger) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		ready, err := st.IsSystemInitialized()
		if err == nil && ready {
			var path string
			path, err = backup.Daily(ctx, cfg.Storage.Path, cfg.Backup.Dir, cfg.Backup.Keep)
			if path != "" {
				logger.Info("daily database snapshot created", "path", path)
			}
		}
		if err != nil && ctx.Err() == nil {
			logger.Warn("automatic backup failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
