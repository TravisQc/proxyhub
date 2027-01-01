package store

import (
	"database/sql"
	"errors"
)

func (s *Store) changeAirportSupply(owner, airportID int64, enabled *bool, remove bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var id int64
	err = tx.QueryRow(`SELECT id FROM airports WHERE id = ? AND (? = 0 OR user_id = ?)`, airportID, owner, owner).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if remove {
		if _, err := tx.Exec(`DELETE FROM airports WHERE id = ?`, airportID); err != nil {
			return err
		}
	} else {
		if _, err := tx.Exec(`UPDATE airports SET enabled = ?, revision = revision + 1 WHERE id = ?`, boolToInt(*enabled), airportID); err != nil {
			return err
		}
	}
	if remove || !*enabled {
		if _, err := tx.Exec(`UPDATE airport_node_origins SET active = 0 WHERE airport_id = ?`, airportID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.sharedCatalogVersion.Add(1)
	return nil
}
