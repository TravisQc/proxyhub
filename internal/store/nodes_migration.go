package store

import "fmt"

// migrateNodesToUpsert 为 nodes 表添加 upsert 所需列并建立按属主隔离的唯一索引。
func (s *Store) migrateNodesToUpsert() error {
	// 1. 添加新列
	if err := s.addColumnIfMissing("nodes", "node_key", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("nodes", "user_id", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("nodes", "stale", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("nodes", "last_seen", "TIMESTAMP"); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("nodes", "detection_last_check", "TIMESTAMP"); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("nodes", "bandwidth_down", "REAL NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("nodes", "bandwidth_up", "REAL NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("nodes", "bandwidth_check", "TIMESTAMP"); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("nodes", "sni", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("nodes", "grpc_service_name", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	// SS 插件(simple-obfs/v2ray-plugin),丢失会让重建订阅不可用
	if err := s.addColumnIfMissing("nodes", "plugin", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("nodes", "plugin_opts", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	// 可用性判定来源标记(""/health/real):quick/real 即时测试都写 detection_last_check,
	// 单靠时间戳区分不了 TCP 快检与真实检测,故需此列(见 ticket 0016)
	if err := s.addColumnIfMissing("nodes", "detection_kind", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	// 最近检测失败原因(见 ticket 0017):分类为有限枚举(timeout/refused/unreachable/
	// handshake/protocol/other),详情为截断短文本;检测成功或从未检测时为空串。
	if err := s.addColumnIfMissing("nodes", "detection_fail_reason", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.addColumnIfMissing("nodes", "detection_fail_detail", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}

	// 2. 回填 node_key（旧行的 node_key 列为空，需从 server/port/sni 计算）
	if err := s.backfillNodeKeys(); err != nil {
		return fmt.Errorf("backfill node_key: %w", err)
	}

	return s.migrateNodePoolOwnership()
}

// backfillNodeKeys 为 node_key 列为空的旧行回填 NodeKey（server:port[:sni]）
func (s *Store) backfillNodeKeys() error {
	// 只更新 node_key 为空的行
	_, err := s.db.Exec(`
		UPDATE nodes
		SET node_key = CASE
			WHEN sni != '' THEN server || ':' || port || ':' || sni
			ELSE server || ':' || port
		END
		WHERE node_key = ''
	`)
	return err
}

// migrateNodePoolOwnership 将旧全局 node_key 索引替换为租户内唯一索引。
func (s *Store) migrateNodePoolOwnership() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var hasScopedIndex bool
	if err := tx.QueryRow(`SELECT EXISTS (
		SELECT 1 FROM sqlite_schema WHERE type = 'index' AND name = 'idx_nodes_user_node_key'
	)`).Scan(&hasScopedIndex); err != nil {
		return fmt.Errorf("inspect node pool index: %w", err)
	}
	if !hasScopedIndex {
		// 兼容还没有任何唯一索引的早期版本，保留同一属主下 position 最小的行。
		if _, err := tx.Exec(`
			DELETE FROM nodes WHERE id IN (
				SELECT id FROM (
					SELECT id, ROW_NUMBER() OVER (PARTITION BY user_id, node_key ORDER BY position, id) AS ordinal
					FROM nodes
				) WHERE ordinal > 1
			)`); err != nil {
			return fmt.Errorf("deduplicate node pool: %w", err)
		}
		if _, err := tx.Exec(`CREATE UNIQUE INDEX idx_nodes_user_node_key ON nodes(user_id, node_key)`); err != nil {
			return fmt.Errorf("create scoped node pool index: %w", err)
		}
	}
	if _, err := tx.Exec(`DROP INDEX IF EXISTS idx_nodes_node_key`); err != nil {
		return fmt.Errorf("drop legacy node pool index: %w", err)
	}

	return tx.Commit()
}
