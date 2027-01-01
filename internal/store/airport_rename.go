package store

import (
	"database/sql"
	"fmt"
)

// renameAirportSource checks private labels; references already use stable IDs.
func renameAirportSource(tx *sql.Tx, owner, id int64, _ string, name string) error {
	var conflict bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM airports WHERE user_id = ? AND id != ? AND name = ?)`, owner, id, name).Scan(&conflict); err != nil {
		return fmt.Errorf("check airport name: %w", err)
	}
	if conflict {
		return ErrAirportNameConflict
	}
	return nil
}
