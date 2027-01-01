package store

import (
	"encoding/json"
	"time"
)

func (s *Store) sharedMonitorSamples(id string, since time.Time, limit int) ([]MonitorSample, error) {
	facts, err := s.SharedNodeFacts(id, "monitor", "")
	if err != nil {
		return nil, err
	}
	result := make([]MonitorSample, 0)
	for _, fact := range facts {
		if fact.EffectiveAt.Before(since) {
			continue
		}
		var sample MonitorSample
		if err := json.Unmarshal(fact.Result, &sample); err != nil {
			return nil, err
		}
		sample.NodeKey, sample.CheckedAt = id, fact.EffectiveAt
		result = append(result, sample)
		if limit > 0 && len(result) >= limit {
			break
		}
	}
	return result, nil
}
