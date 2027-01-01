package store

import (
	"fmt"
	"time"
)

// HealthRecord 一次节点健康检查记录
type HealthRecord struct {
	StartedAt      time.Time
	CheckedAt      time.Time
	OptionsVersion string
	UserID         int64
	NodeKey        string
	Name           string
	Source         string
	Available      bool
	LatencyMS      int
}

// RecordHealth 批量写入健康检查结果
func (s *Store) RecordHealth(records []HealthRecord) error {
	if len(records) > 0 {
		var legacy []HealthRecord
		for _, rec := range records {
			if !isSharedNodeID(rec.NodeKey) {
				legacy = append(legacy, rec)
				continue
			}
			started, finished, version, valid := sharedMeasurementMetadata(rec.StartedAt, rec.CheckedAt, rec.OptionsVersion)
			if !valid {
				continue
			}
			kind := "availability:health"
			if rec.OptionsVersion == "" {
				kind = "history:health"
			}
			view := DetectionResultView{TargetName: "connectivity", Available: rec.Available, Latency: rec.LatencyMS, CheckedAt: started}
			if err := s.SaveSharedNodeFact(rec.NodeKey, kind, version, started, finished, view); err != nil {
				return err
			}
		}
		if len(legacy) != len(records) {
			return s.RecordHealth(legacy)
		}
	}
	if len(records) == 0 {
		return nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	stmt, err := tx.Prepare(
		`INSERT INTO node_health (node_key, name, source, available, latency_ms, user_id) VALUES (?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("prepare: %w", err)
	}
	defer stmt.Close()

	for _, rec := range records {
		if _, err := stmt.Exec(rec.NodeKey, rec.Name, rec.Source, boolToInt(rec.Available), rec.LatencyMS, rec.UserID); err != nil {
			return fmt.Errorf("insert health: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// PruneHealth 清理 N 天前的健康历史，避免数据库无限增长
func (s *Store) PruneHealth(days int) error {
	_, err := s.db.Exec(
		fmt.Sprintf(`DELETE FROM node_health WHERE checked_at < datetime('now', '-%d days')`, days))
	if err != nil {
		return fmt.Errorf("prune health: %w", err)
	}
	_, err = s.db.Exec(`DELETE FROM shared_node_facts WHERE effective_at < ? AND (probe_kind LIKE 'availability:%' OR probe_kind LIKE 'target:%' OR probe_kind LIKE 'test:%' OR probe_kind LIKE 'history:%' OR probe_kind='bandwidth')`, sharedFactTime(time.Now().AddDate(0, 0, -days)))
	return err
}
