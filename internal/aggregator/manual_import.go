package aggregator

import (
	"context"
	"fmt"

	"github.com/taliove/proxyhub/internal/store"
	"github.com/taliove/proxyhub/internal/subscription"
)

// ImportManualAirportNodes 手动机场粘贴导入的入池入口(同步 HTTP,非任务)。
//
// 凭证红线:粘贴内容含节点凭证,做成 job kind 会把内容落进 params_json
// (任务中心 API 原样回显,等于凭证持久化);故走同步调用,内容不落库/日志。
//
// 互斥语义与单机场刷新一致:refreshStartMu 临界区内做冲突检查 + upsert,
// 全量刷新、同机场单机场刷新、同机场机场测试任一在跑即 ErrRefreshConflict(409)。
// upsert 语义同单机场刷新:该机场旧节点 carry-forward,其他机场不动,不跑健康检查。
// ctx 透传给地区识别 L3 的 DNS(请求取消即中断,识别 best-effort 不阻断导入)。
func (a *Aggregator) ImportManualAirportNodes(ctx context.Context, airport *store.Airport, nodes []*subscription.Node) error {
	a.refreshStartMu.Lock()
	defer a.refreshStartMu.Unlock()

	if err := a.checkAirportMutation(airport.ID); err != nil {
		return err
	}
	// 解析粘贴内容期间用户可能已在另一窗口改名,不能让旧名重新入池。
	current, err := a.st.GetAirportByIDForUser(airport.UserID, airport.ID)
	if err != nil {
		return err
	}

	// 属主打标:导入节点归属机场属主分片(未归属行归一到超管,同拉取路径)。
	owner := a.ownerUserID(airport.UserID)
	for _, n := range nodes {
		n.UserID = owner
		n.Source = current.Name
	}

	// 分片 upsert 按 (机场名, 属主) 双重限定(issue #143 跨用户隔离):
	// 两用户同名机场的手动导入互不影响。
	if err := a.poolOps.UpsertAirportNodes(ctx, current.Name, owner, nodes); err != nil {
		return fmt.Errorf("upsert airport nodes: %w", err)
	}
	return a.reloadAirportNodes(owner, current.Name, nodes)
}
