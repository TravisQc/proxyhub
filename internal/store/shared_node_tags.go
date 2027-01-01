package store

func (s *Store) replaceSharedNodeTags(id string, tags []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := sharedNodeExists(tx, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM shared_node_tags WHERE node_id=?`, id); err != nil {
		return err
	}
	for _, tag := range tags {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO shared_node_tags(node_id,tag)VALUES(?,?)`, id, tag); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.sharedCatalogVersion.Add(1)
	return nil
}

func (s *Store) listMixedNodeTags(owner int64, ids []string) (map[string][]string, error) {
	result := make(map[string][]string)
	var legacy []string
	for _, id := range ids {
		if !isSharedNodeID(id) {
			legacy = append(legacy, id)
			continue
		}
		rows, err := s.db.Query(`SELECT tag FROM shared_node_tags WHERE node_id=? ORDER BY tag`, id)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var tag string
			if err := rows.Scan(&tag); err != nil {
				rows.Close()
				return nil, err
			}
			result[id] = append(result[id], tag)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	if len(legacy) > 0 {
		old, err := s.ListNodeTagsForUser(owner, legacy)
		if err != nil {
			return nil, err
		}
		for id, tags := range old {
			result[id] = tags
		}
	}
	return result, nil
}
