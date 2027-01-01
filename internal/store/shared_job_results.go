package store

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/taliove/proxyhub/internal/jobs"
)

type requestedExamExecution struct {
	kind, version         string
	createdAt, finishedAt time.Time
}

// SharedExamHistoryForJob resolves an authorized parent's explicit execution
// associations. A late waiter can consume an execution that predates its parent;
// unrelated measurements in the parent's lifetime are never treated as results.
// The returned public entry deliberately carries no private parent job ID.
func (s *Store) SharedExamHistoryForJob(parent *jobs.Record, nodeID string) (*ExamHistoryEntry, error) {
	if parent == nil || parent.ID <= 0 || !isSharedNodeID(nodeID) {
		return nil, nil
	}
	executions, err := s.requestedExamExecutions(parent.ID, nodeID)
	if err != nil || len(executions) == 0 {
		return nil, err
	}
	facts, err := s.SharedNodeFacts(nodeID, "exam", "")
	if err != nil {
		return nil, err
	}
	for _, fact := range facts {
		for _, execution := range executions {
			if fact.OptionsVersion != execution.version || fact.EffectiveAt.Before(execution.createdAt) ||
				fact.EffectiveAt.After(execution.finishedAt) || fact.FinishedAt.Before(fact.EffectiveAt) || fact.FinishedAt.After(execution.finishedAt) {
				continue
			}
			var entry ExamHistoryEntry
			if err := json.Unmarshal(fact.Result, &entry); err != nil {
				return nil, fmt.Errorf("decode requested shared exam: %w", err)
			}
			if entry.Report.ProbeKind != execution.kind {
				continue
			}
			entry.ID, entry.NodeKey, entry.CreatedAt, entry.JobID = fact.ID, fact.NodeID, fact.EffectiveAt, 0
			return &entry, nil
		}
	}
	return nil, nil
}

func (s *Store) requestedExamExecutions(parentID int64, nodeID string) ([]requestedExamExecution, error) {
	rows, err := s.db.Query(`SELECT DISTINCT j.id,j.params_json,j.created_at,j.updated_at
		FROM jobs j JOIN job_requests r ON r.job_id=j.id
		WHERE r.parent_job_id=? AND j.kind='shared_probe' AND j.scope='shared' AND j.status='done'
		ORDER BY j.id DESC`, parentID)
	if err != nil {
		return nil, fmt.Errorf("query requested shared executions: %w", err)
	}
	defer rows.Close()
	var executions []requestedExamExecution
	for rows.Next() {
		var id int64
		var raw, created, finished string
		if err := rows.Scan(&id, &raw, &created, &finished); err != nil {
			return nil, fmt.Errorf("scan requested shared execution: %w", err)
		}
		var params struct {
			NodeID         string `json:"node_id"`
			Kind           string `json:"kind"`
			OptionsVersion string `json:"options_version"`
		}
		if err := json.Unmarshal([]byte(raw), &params); err != nil {
			return nil, fmt.Errorf("decode requested shared execution: %w", err)
		}
		if params.NodeID != nodeID || params.OptionsVersion == "" {
			continue
		}
		switch params.Kind {
		case "exam", "exam_backfill", "exam_simplified", "exam_stability":
		default:
			continue
		}
		execution := requestedExamExecution{kind: params.Kind, version: params.OptionsVersion, createdAt: parseTimeOrZero(&created), finishedAt: parseTimeOrZero(&finished)}
		if !execution.createdAt.IsZero() && !execution.finishedAt.Before(execution.createdAt) {
			executions = append(executions, execution)
		}
	}
	return executions, rows.Err()
}
