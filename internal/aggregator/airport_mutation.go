package aggregator

import (
	"fmt"
	"slices"
	"time"

	"github.com/taliove/proxyhub/internal/subscription"
)

// checkAirportMutation 改名和粘贴导入共享刷新/测试互斥规则。调用方持 refreshStartMu。
func (a *Aggregator) checkAirportMutation(id int64) error {
	key := refreshJobKey(id)
	for _, running := range a.refreshJobs.RunningKeys(refreshJobKindName) {
		if running == refreshKeyAll || running == key {
			return fmt.Errorf("%w: running refresh %s", ErrRefreshConflict, running)
		}
	}
	if a.airportTestConflict != nil {
		if testKey, ok := a.airportTestConflict(id); ok {
			return fmt.Errorf("%w: airport test %s running", ErrRefreshConflict, testKey)
		}
	}
	return nil
}

// UpdateAirportForUser 改名与刷新/测试的发起互斥。先提交数据库,再同步内存来源;
// 不重新载入整个池,保留节点的即时检测状态及只存内存的分享链接。
func (a *Aggregator) UpdateAirportForUser(userID, id int64, name, url, abbr string) error {
	a.refreshStartMu.Lock()
	defer a.refreshStartMu.Unlock()
	ap, err := a.st.GetAirportByIDForUser(userID, id)
	if err != nil {
		return err
	}
	if ap.Name == name {
		return a.st.UpdateAirportForUser(userID, id, name, url, abbr)
	}
	if err := a.checkAirportMutation(id); err != nil {
		return err
	}
	if err := a.st.UpdateAirportForUser(userID, id, name, url, abbr); err != nil {
		return err
	}
	owner := a.ownerUserID(ap.UserID)
	a.mu.Lock()
	defer a.mu.Unlock()
	pool := slices.Clone(a.pools[owner])
	for i, n := range pool {
		if n.Source == ap.Name {
			updated := *n
			updated.Source = name
			pool[i] = &updated
		}
	}
	a.pools[owner] = pool
	return nil
}

// reloadAirportNodes 单机场提交后只替换该来源。调用方持 refreshStartMu,使并行刷新
// 的快照读取和发布有序;其他来源从最新内存池取,不丢失其未持久化字段。
func (a *Aggregator) reloadAirportNodes(owner int64, source string, fresh []*subscription.Node) error {
	shard, err := a.st.LoadNodePoolShard(owner, source)
	if err != nil {
		return fmt.Errorf("airport saved but live pool reload failed: %w", err)
	}
	byKey := make(map[string]*subscription.Node, len(fresh))
	for _, n := range fresh {
		byKey[n.NodeKey()] = n
	}
	committed := make(map[string]bool, len(shard))
	for _, n := range shard {
		key := n.NodeKey()
		committed[key] = true
		if incoming := byKey[key]; incoming != nil && !n.Stale {
			n.RawLink, n.DisplayName = incoming.RawLink, incoming.DisplayName
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	pool := a.pools[owner]
	next := make([]*subscription.Node, 0, len(pool)+len(shard))
	for _, n := range pool {
		if n.Source != source && (n.Source == subscription.SourceSelfHosted || !committed[n.NodeKey()]) {
			next = append(next, n)
		}
	}
	a.pools[owner] = append(next, shard...)
	a.lastUpdate = time.Now()
	return nil
}
