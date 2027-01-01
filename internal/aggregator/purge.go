package aggregator

import "errors"

var ErrPurgeConflict = errors.New("purge conflicts with a running refresh job")

func (a *Aggregator) PurgeAirportNodes() (int, error) { return a.PurgeAirportNodesForUser(0) }

// PurgeAirportNodesForUser withdraws URL origins globally. Its HTTP entry
// requires an admin; manual origins and persistent identities are retained.
func (a *Aggregator) PurgeAirportNodesForUser(_ int64) (int, error) {
	a.refreshStartMu.Lock()
	defer a.refreshStartMu.Unlock()
	before := 0
	for _, n := range a.Nodes() {
		if !n.Stale {
			before++
		}
	}
	err := a.st.ClearURLAirportSnapshots()
	if err != nil {
		return 0, err
	}
	if err := a.reloadSharedPool(); err != nil {
		return 0, err
	}
	active := 0
	for _, n := range a.Nodes() {
		if !n.Stale {
			active++
		}
	}
	return before - active, nil
}
