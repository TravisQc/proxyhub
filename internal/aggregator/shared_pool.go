package aggregator

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subscription"
)

// reloadSharedPool publishes one immutable catalog after a committed mutation.
func (a *Aggregator) reloadSharedPool() error {
	a.catalogMu.Lock()
	defer a.catalogMu.Unlock()
	version := a.st.SharedCatalogVersion()
	nodes, err := a.st.LoadSharedNodePool()
	if err != nil {
		return fmt.Errorf("load shared catalog: %w", err)
	}
	a.mu.Lock()
	a.pool = nodes
	a.catalogVersion = version
	a.lastUpdate = time.Now()
	a.mu.Unlock()
	return nil
}

// sharedSnapshot refreshes invalidated state before exposing a catalog to readers.
func (a *Aggregator) sharedSnapshot() []*subscription.Node {
	if a.st != nil {
		a.mu.RLock()
		version := a.catalogVersion
		a.mu.RUnlock()
		if version != a.st.SharedCatalogVersion() {
			if err := a.reloadSharedPool(); err != nil {
				a.logger.Error("reload shared catalog failed", "error", err)
				return nil
			}
		}
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return slices.Clone(a.pool)
}

// submitAirportSnapshot commits a captured source revision before scheduling probes.
func (a *Aggregator) submitAirportSnapshot(ctx context.Context, airport *store.Airport, nodes []*subscription.Node) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := a.poolOps.CommitAirportNodes(ctx, airport, nodes); err != nil {
		return err
	}
	return a.reloadSharedPool()
}

func (a *Aggregator) nodesForFetchedAirports(fetched *fetchResult) []*subscription.Node {
	ids := make(map[int64]bool, len(fetched.airportIDs))
	for _, id := range fetched.airportIDs {
		ids[id] = true
	}
	var result []*subscription.Node
	for _, n := range a.Nodes() {
		if n.Stale || n.GlobalDisabled {
			continue
		}
		for _, id := range n.OriginIDs {
			if ids[id] {
				copyNode := *n
				result = append(result, &copyNode)
				break
			}
		}
	}
	return result
}
