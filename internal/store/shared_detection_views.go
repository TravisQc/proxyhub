package store

import (
	"encoding/json"
	"sort"
	"strings"

	"github.com/taliove/proxyhub/internal/detection"
	"github.com/taliove/proxyhub/internal/subscription"
)

func hasSharedNodeIDs(ids []string) bool {
	for _, id := range ids {
		if isSharedNodeID(id) {
			return true
		}
	}
	return false
}

func (s *Store) latestMixedDetectionResults(userID int64, ids []string) (map[string][]DetectionResultView, error) {
	result := make(map[string][]DetectionResultView)
	var legacy []string
	for _, id := range ids {
		if !isSharedNodeID(id) {
			legacy = append(legacy, id)
			continue
		}
		facts, err := s.SharedNodeFacts(id, "", "")
		if err != nil {
			return nil, err
		}
		seen := make(map[string]bool)
		for _, fact := range facts {
			if !strings.HasPrefix(fact.ProbeKind, "target:") && !strings.HasPrefix(fact.ProbeKind, "test:") && !strings.HasPrefix(fact.ProbeKind, "availability:") && fact.ProbeKind != "bandwidth" {
				continue
			}
			var view DetectionResultView
			if err := json.Unmarshal(fact.Result, &view); err != nil {
				return nil, err
			}
			if seen[view.TargetName] {
				continue
			}
			seen[view.TargetName] = true
			view.CheckedAt = fact.EffectiveAt
			result[id] = append(result[id], view)
		}
		sort.Slice(result[id], func(i, j int) bool { return result[id][i].TargetName < result[id][j].TargetName })
	}
	if len(legacy) > 0 {
		old, err := s.GetLatestDetectionResultsForUser(userID, legacy)
		if err != nil {
			return nil, err
		}
		for id, views := range old {
			result[id] = views
		}
	}
	return result, nil
}

func (s *Store) saveSharedExam(nodeID string, report detection.ExamReport, _ int64) error {
	started, finished, version, valid := sharedMeasurementMetadata(report.StartedAt, report.CheckedAt, report.OptionsVersion)
	if !valid {
		return nil
	}
	entry := ExamHistoryEntry{NodeKey: nodeID, Report: report, CreatedAt: started}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := insertSharedFact(tx, nodeID, "exam", version, started, finished, entry); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM shared_node_facts WHERE node_id=? AND probe_kind='exam' AND id NOT IN (SELECT id FROM shared_node_facts WHERE node_id=? AND probe_kind='exam' ORDER BY effective_at DESC,id DESC LIMIT ?)`, nodeID, nodeID, examHistoryRetention); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.sharedCatalogVersion.Add(1)
	return nil
}

func (s *Store) sharedExamEntries(nodeID string, complete bool) ([]ExamHistoryEntry, error) {
	facts, err := s.SharedNodeFacts(nodeID, "exam", "")
	if err != nil {
		return nil, err
	}
	result := make([]ExamHistoryEntry, 0)
	for _, fact := range facts {
		var entry ExamHistoryEntry
		if err := json.Unmarshal(fact.Result, &entry); err != nil {
			return nil, err
		}
		if complete && entry.Report.Source == detection.ExamSourceStabilityCheck {
			continue
		}
		entry.ID, entry.NodeKey, entry.CreatedAt = fact.ID, fact.NodeID, fact.EffectiveAt
		entry.JobID = 0
		result = append(result, entry)
	}
	return result, nil
}

func (s *Store) latestSharedExam(nodeID string, complete bool) (*ExamHistoryEntry, error) {
	entries, err := s.sharedExamEntries(nodeID, complete)
	if err != nil || len(entries) == 0 {
		return nil, err
	}
	return &entries[0], nil
}

// loadSharedExamRegions uses the same effective-time order as sharedExamEntries.
// A later failed/partial egress does not erase the latest valid public country.
func (s *Store) loadSharedExamRegions(nodes []*subscription.Node) error {
	byID := make(map[string]*subscription.Node, len(nodes))
	for _, node := range nodes {
		byID[node.ID] = node
	}
	rows, err := s.db.Query(`SELECT node_id,result_json FROM shared_node_facts WHERE probe_kind='exam' ORDER BY effective_at DESC,id DESC`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return err
		}
		node := byID[id]
		if node == nil {
			continue
		}
		var entry ExamHistoryEntry
		if err := json.Unmarshal([]byte(raw), &entry); err != nil {
			return err
		}
		if entry.Report.Egress == nil || entry.Report.Egress.IPv4 == nil || entry.Report.Egress.IPv4.Error != "" {
			continue
		}
		country := strings.ToUpper(strings.TrimSpace(entry.Report.Egress.IPv4.CountryCode))
		if len(country) != 2 || country[0] < 'A' || country[0] > 'Z' || country[1] < 'A' || country[1] > 'Z' {
			continue
		}
		node.Region = country
		delete(byID, id)
	}
	return rows.Err()
}

func (s *Store) mixedExamReports(userID int64, ids []string, complete bool) (map[string]ExamHistoryEntry, error) {
	result := make(map[string]ExamHistoryEntry)
	var legacy []string
	for _, id := range ids {
		if !isSharedNodeID(id) {
			legacy = append(legacy, id)
			continue
		}
		entry, err := s.latestSharedExam(id, complete)
		if err != nil {
			return nil, err
		}
		if entry != nil {
			result[id] = *entry
		}
	}
	if len(legacy) > 0 {
		var old map[string]ExamHistoryEntry
		var err error
		if complete {
			old, err = s.LatestCompleteExamReportsForUser(userID, legacy)
		} else {
			old, err = s.LatestExamReports(legacy)
		}
		if err != nil {
			return nil, err
		}
		for key, entry := range old {
			result[key] = entry
		}
	}
	return result, nil
}
