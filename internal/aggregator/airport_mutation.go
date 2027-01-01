package aggregator

import (
	"fmt"
	"github.com/taliove/proxyhub/internal/subscription"
)

// checkAirportMutation protects name edits against private refresh diagnostics.
func (a *Aggregator) checkAirportMutation(id int64) error {
	key := refreshJobKey(id)
	for _, running := range a.refreshJobs.RunningKeys(refreshJobKindName) {
		if running == refreshKeyAll || running == key {
			return fmt.Errorf("%w: running refresh %s", ErrRefreshConflict, running)
		}
	}
	if a.airportTestConflict != nil {
		if _, ok := a.airportTestConflict(id); ok {
			return ErrRefreshConflict
		}
	}
	return nil
}

func (a *Aggregator) UpdateAirportForUser(userID, id int64, name, url, abbr string) error {
	a.refreshStartMu.Lock()
	defer a.refreshStartMu.Unlock()
	if err := a.st.UpdateAirportForUser(userID, id, name, url, abbr); err != nil {
		return err
	}
	return a.reloadSharedPool()
}

func (a *Aggregator) reloadAirportNodes(_ int64, _ string, _ []*subscription.Node) error {
	return a.reloadSharedPool()
}
