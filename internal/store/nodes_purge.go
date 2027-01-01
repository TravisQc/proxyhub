package store

import (
	"fmt"

	"github.com/taliove/proxyhub/internal/subscription"
)

// DeleteAirportNodes 一次性删除 nodes 表中全部机场节点(source != self-hosted),自建节点豁免。
// 返回删除的节点数。语义定义见 CONTEXT.md「机场节点清空」。
//
// 关联表语义:
//   - node_blocks / node_overrides 保留:屏蔽与名称/地区覆盖是跨刷新、跨清空的持久语义,
//     同 key 节点重新入池后继续生效(与 purgeExpiredStaleNodes 的保留惯例一致)。
//   - node_tags 随节点删除:标签由检测结果派生,节点不在池即失去意义
//     (同 pruneStaleNodeTags 惯例),节点重新入池并检测后重算。
//
// 单事务执行,失败整体回滚。
func (s *Store) DeleteAirportNodes() (int64, error) {
	return s.DeleteAirportNodesForUser(0)
}

// DeleteAirportNodesForUser 删除指定用户分片的机场节点(ticket 07);
// userID=0 为旧行为(跨用户全清)。关联表语义同 DeleteAirportNodes。
// 手动机场节点豁免(2026-07-29 决策):无 URL 可拉,清空后永不回来——
// 豁免经 SQL 子查询同事务判定,不在"列名-删除"两步间留竞态窗口。
func (s *Store) DeleteAirportNodesForUser(userID int64) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	// 按节点属主匹配手动机场,以免同名机场互相影响。
	filter := ` WHERE source != ? AND NOT EXISTS (
		SELECT 1 FROM airports
		WHERE source_type = ? AND airports.user_id = nodes.user_id AND airports.name = nodes.source
	)`
	args := []any{subscription.SourceSelfHosted, AirportSourceManual}
	if userID > 0 {
		filter += ` AND user_id = ?`
		args = append(args, userID)
	}

	// 先按属主和节点键删除标签,再删除相同范围内的机场节点。
	tagQuery := `DELETE FROM node_tags WHERE (user_id, node_key) IN (
		SELECT user_id, node_key FROM nodes` + filter + `)`
	if _, err := tx.Exec(tagQuery, args...); err != nil {
		return 0, fmt.Errorf("delete airport node tags: %w", err)
	}

	res, err := tx.Exec(`DELETE FROM nodes`+filter, args...)
	if err != nil {
		return 0, fmt.Errorf("delete airport nodes: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("rows affected: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit purge airport nodes: %w", err)
	}
	return affected, nil
}
