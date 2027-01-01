package generator

import (
	"fmt"

	"github.com/taliove/proxyhub/internal/subscription"
)

// uniqueName 保证节点名称唯一（Clash 要求）
func uniqueName(name string, seen map[string]int) string {
	if name == "" {
		name = "节点"
	}
	next := seen[name]
	if next == 0 {
		seen[name] = 1
		return name
	}
	for suffix := next + 1; ; suffix++ {
		candidate := fmt.Sprintf("%s-%d", name, suffix)
		if _, exists := seen[candidate]; exists {
			continue
		}
		seen[name] = suffix
		seen[candidate] = 1
		return candidate
	}
}

// ClashProxy renders the same connection options used by catalog identity.
func ClashProxy(node *subscription.Node, name string) (map[string]any, error) {
	opts, err := subscription.ConnectionOptions(node)
	if err != nil {
		return nil, err
	}
	opts["name"] = name
	return opts, nil
}
