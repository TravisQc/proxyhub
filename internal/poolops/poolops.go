// Package poolops 提供基于机场 ID 与来源版本的共享池快照操作。
package poolops

import (
	"context"
	"fmt"
	"slices"

	"github.com/taliove/proxyhub/internal/region"
	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subscription"
)

// Operations addresses contributions by immutable airport ID and revision.
type Operations interface {
	LoadPoolByAirport(airportID int64) ([]*subscription.Node, error)
	CommitAirportNodes(ctx context.Context, airport *store.Airport, nodes []*subscription.Node) error
}

// StoreAdapter 以 store.Store 为底的 Operations 实现。
type StoreAdapter struct {
	store *store.Store
	rec   *region.Recognizer // 统一三层地区识别器(issue #37);nil = 跳过识别
}

// NewStoreAdapter 创建基于 store 的池操作适配器。
// rec 为统一地区识别器,与 aggregator 全量刷新共用同一实例同一口径;
// 传 nil 跳过地区识别(仅测试)。
func NewStoreAdapter(st *store.Store, rec *region.Recognizer) *StoreAdapter {
	return &StoreAdapter{store: st, rec: rec}
}

// LoadPoolByAirport returns current, enabled contributions for one source.
func (a *StoreAdapter) LoadPoolByAirport(airportID int64) ([]*subscription.Node, error) {
	nodes, err := a.store.LoadSharedNodesForAirport(airportID)
	if err != nil {
		return nil, fmt.Errorf("load airport contributions: %w", err)
	}
	return slices.DeleteFunc(nodes, func(n *subscription.Node) bool { return n.Stale || n.GlobalDisabled }), nil
}

// CommitAirportNodes applies one source snapshot using its captured revision.
func (a *StoreAdapter) CommitAirportNodes(ctx context.Context, airport *store.Airport, nodes []*subscription.Node) error {
	if airport == nil {
		return store.ErrInvalidInput
	}
	prepared := make([]*subscription.Node, 0, len(nodes))
	for _, n := range nodes {
		if n != nil {
			prepared = append(prepared, subscription.CloneNode(n))
		}
	}
	if a.rec != nil {
		reqs := make([]region.Request, len(prepared))
		for i, n := range prepared {
			reqs[i] = region.Request{Name: n.Name, Server: n.Server}
		}
		codes := a.rec.RecognizeBatch(ctx, reqs)
		for i, n := range prepared {
			n.Region = codes[i]
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := a.store.CommitAirportSnapshot(airport.ID, airport.Revision, prepared)
	return err
}
