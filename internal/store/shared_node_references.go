package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
)

// NodeReferenceIssue preserves private conflicts for explicit user repair.
type NodeReferenceIssue struct {
	ResourceType  string `json:"resource_type"`
	ResourceID    string `json:"resource_id"`
	LegacyKey     string `json:"legacy_key"`
	InvalidReason string `json:"invalid_reason"`
}

func (s *Store) ListNodeReferenceIssuesForUser(userID int64) ([]NodeReferenceIssue, error) {
	rows, err := s.db.Query(`SELECT resource_type, resource_id, legacy_key, invalid_reason FROM node_reference_issues WHERE user_id = ? ORDER BY resource_type, resource_id, legacy_key`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]NodeReferenceIssue, 0)
	for rows.Next() {
		var issue NodeReferenceIssue
		if err := rows.Scan(&issue.ResourceType, &issue.ResourceID, &issue.LegacyKey, &issue.InvalidReason); err != nil {
			return nil, err
		}
		result = append(result, issue)
	}
	return result, rows.Err()
}

func saveReferenceIssue(tx *sql.Tx, owner int64, kind, resource, key, reason string) error {
	_, err := tx.Exec(`INSERT OR REPLACE INTO node_reference_issues(user_id, resource_type, resource_id, legacy_key, invalid_reason) VALUES (?, ?, ?, ?, ?)`, owner, kind, resource, key, reason)
	return err
}

func migratePrivateNodeReferences(tx *sql.Tx) error {
	for _, table := range []string{"node_blocks", "node_overrides", "name_slots"} {
		if err := migrateReferenceTable(tx, table); err != nil {
			return err
		}
	}
	rows, err := tx.Query(`SELECT id, user_id, node_picks, conditions FROM endpoints`)
	if err != nil {
		return err
	}
	type endpointRef struct {
		id, owner         int64
		picks, conditions string
	}
	var endpoints []endpointRef
	for rows.Next() {
		var e endpointRef
		if err := rows.Scan(&e.id, &e.owner, &e.picks, &e.conditions); err != nil {
			rows.Close()
			return err
		}
		endpoints = append(endpoints, e)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, e := range endpoints {
		picks, err := migrateEndpointPicks(tx, e.owner, e.id, e.picks)
		if err != nil {
			return err
		}
		conditions, err := migrateEndpointAirportConditions(tx, e.owner, e.id, e.conditions)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE endpoints SET node_picks = ?, conditions = ? WHERE id = ?`, picks, conditions, e.id); err != nil {
			return err
		}
	}
	return nil
}

func migrateReferenceTable(tx *sql.Tx, table string) error {
	rows, err := tx.Query(`SELECT rowid, user_id, node_key FROM ` + table + ` WHERE node_key != '' ORDER BY rowid`)
	if err != nil {
		return err
	}
	type referenceRow struct {
		id, owner int64
		key       string
	}
	var refs []referenceRow
	for rows.Next() {
		var ref referenceRow
		if err := rows.Scan(&ref.id, &ref.owner, &ref.key); err != nil {
			rows.Close()
			return err
		}
		refs = append(refs, ref)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, ref := range refs {
		mapped, err := resolveLegacyNodeRef(tx, ref.owner, 0, ref.key)
		if err != nil {
			return err
		}
		if mapped.NodeID != "" {
			var conflict bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM `+table+` WHERE user_id = ? AND node_key = ? AND rowid != ?)`, ref.owner, mapped.NodeID, ref.id).Scan(&conflict); err != nil {
				return err
			}
			if conflict {
				mapped.InvalidReason = "merged_personal_reference_conflict"
			} else {
				if _, err := tx.Exec(`UPDATE `+table+` SET node_key = ? WHERE rowid = ?`, mapped.NodeID, ref.id); err != nil {
					return err
				}
				continue
			}
		}
		if err := saveReferenceIssue(tx, ref.owner, table, strconv.FormatInt(ref.id, 10), ref.key, mapped.InvalidReason); err != nil {
			return err
		}
	}
	return nil
}

func migrateEndpointPicks(tx *sql.Tx, owner, endpointID int64, raw string) (string, error) {
	if raw == "" {
		return raw, nil
	}
	picks, err := ParseNodePicks(raw)
	if err != nil {
		if err := saveReferenceIssue(tx, owner, "endpoint_pick", strconv.FormatInt(endpointID, 10), raw, "invalid_legacy_picks"); err != nil {
			return "", err
		}
		picks = []NodePick{{Key: "invalid_legacy_picks", InvalidReason: "invalid_legacy_picks"}}
	}
	seen := make(map[string]bool)
	for i := range picks {
		oldKey := picks[i].Key
		ref, err := resolveLegacyNodeRef(tx, owner, 0, oldKey)
		if err != nil {
			return "", err
		}
		if ref.NodeID != "" && !seen[ref.NodeID] {
			picks[i].Key = ref.NodeID
			seen[ref.NodeID] = true
			continue
		}
		if ref.NodeID != "" {
			ref.InvalidReason = "merged_pick_conflict"
		}
		picks[i].InvalidReason = ref.InvalidReason
		if picks[i].Key == "" {
			picks[i].Key = "invalid_empty_pick"
		}
		if err := saveReferenceIssue(tx, owner, "endpoint_pick", strconv.FormatInt(endpointID, 10), oldKey, ref.InvalidReason); err != nil {
			return "", err
		}
	}
	encoded, err := json.Marshal(picks)
	return string(encoded), err
}

func migrateEndpointAirportConditions(tx *sql.Tx, owner, endpointID int64, raw string) (string, error) {
	if raw == "" {
		return raw, nil
	}
	var condition map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &condition); err != nil || condition == nil {
		if err := saveReferenceIssue(tx, owner, "endpoint_condition", strconv.FormatInt(endpointID, 10), "", "invalid_legacy_conditions"); err != nil {
			return "", err
		}
		return `{"airport_ids":[-1],"invalid_airports":["invalid_legacy_conditions"]}`, nil
	}
	var names []string
	if data, exists := condition["airports"]; !exists {
		return raw, nil
	} else if err := json.Unmarshal(data, &names); err != nil {
		names = []string{"invalid_legacy_airports"}
	}
	if len(names) == 0 {
		delete(condition, "airports")
		data, err := json.Marshal(condition)
		return string(data), err
	}
	ids := make([]int64, 0, len(names))
	invalid := make([]string, 0)
	for _, name := range names {
		var count, id int64
		if err := tx.QueryRow(`SELECT COUNT(*), COALESCE(MIN(id), 0) FROM airports WHERE user_id = ? AND name = ?`, owner, name).Scan(&count, &id); err != nil {
			return "", err
		}
		if count != 1 {
			id = -1
			invalid = append(invalid, name)
		}
		ids = append(ids, id)
	}
	delete(condition, "airports")
	data, err := json.Marshal(ids)
	if err != nil {
		return "", err
	}
	condition["airport_ids"] = data
	if len(invalid) > 0 {
		data, err := json.Marshal(invalid)
		if err != nil {
			return "", err
		}
		condition["invalid_airports"] = data
		if err := saveReferenceIssue(tx, owner, "endpoint_condition", strconv.FormatInt(endpointID, 10), fmt.Sprint(invalid), "unmapped_airport_condition"); err != nil {
			return "", err
		}
	}
	encoded, err := json.Marshal(condition)
	return string(encoded), err
}
