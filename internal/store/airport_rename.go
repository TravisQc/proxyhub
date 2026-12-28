package store

import (
	"database/sql"
	"fmt"

	"github.com/taliove/proxyhub/internal/subscription"
)

// renameAirportSource 只迁移当前业务数据,不改 node_health、刷新诊断等历史快照。
func renameAirportSource(tx *sql.Tx, owner, id int64, oldName, name string) error {
	// 旧库的同名机场或自建保留名无法拆分;新名即便没有机场,也可能还有
	// 已删除机场留下的在架/下架节点。两种情况都不能直接合并分片。
	if oldName == subscription.SourceSelfHosted || name == subscription.SourceSelfHosted {
		return ErrAirportNameConflict
	}
	var conflict bool
	err := tx.QueryRow(`SELECT EXISTS (
		SELECT 1 FROM airports WHERE user_id = ? AND id != ? AND name IN (?, ?)
	) OR EXISTS (SELECT 1 FROM nodes WHERE user_id = ? AND source = ?)`,
		owner, id, oldName, name, owner, name).Scan(&conflict)
	if err != nil {
		return fmt.Errorf("check airport name: %w", err)
	}
	if conflict {
		return ErrAirportNameConflict
	}
	if _, err := tx.Exec(`UPDATE nodes SET source = ? WHERE user_id = ? AND source = ?`, name, owner, oldName); err != nil {
		return fmt.Errorf("rename node source: %w", err)
	}

	// subfilter.Conditions.Airports 按来源名精确匹配。仅替换数组中命中的项,
	// 保留顺序、关键词及未知字段;空条件和非字符串数组不改写。
	_, err = tx.Exec(`UPDATE endpoints SET conditions = json_set(conditions, '$.airports', json((
		SELECT json_group_array(CASE value WHEN ? THEN ? ELSE value END ORDER BY key)
		FROM json_each(conditions, '$.airports')
	))) WHERE user_id = ? AND json_valid(conditions) AND json_type(conditions, '$.airports') = 'array'
		AND EXISTS (SELECT 1 FROM json_each(conditions, '$.airports') WHERE value = ?)
		AND NOT EXISTS (SELECT 1 FROM json_each(conditions, '$.airports') WHERE type != 'text')`,
		oldName, name, owner, oldName)
	if err != nil {
		return fmt.Errorf("rename airport in endpoint conditions: %w", err)
	}
	return nil
}
