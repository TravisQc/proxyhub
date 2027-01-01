package generator

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/taliove/proxyhub/internal/subscription"
)

func retainedShareQuery(node *subscription.Node) url.Values {
	query := make(url.Values)
	for key, value := range node.ShareOptions {
		switch values := value.(type) {
		case []string:
			query[key] = append([]string(nil), values...)
		case []any:
			for _, item := range values {
				query.Add(key, fmt.Sprint(item))
			}
		default:
			query.Set(key, fmt.Sprint(value))
		}
	}
	return query
}

func applyShareTransport(query url.Values, node *subscription.Node) {
	if node.SNI != "" {
		query.Set("sni", node.SNI)
	}
	if node.Network != "" && node.Network != "tcp" {
		query.Set("type", node.Network)
	}
	if node.Network == "grpc" {
		if node.GrpcServiceName != "" {
			query.Set("serviceName", node.GrpcServiceName)
		}
		if node.GrpcAuthority != "" {
			query.Set("authority", node.GrpcAuthority)
		}
	}
	if node.Network == "ws" {
		path, host := shareWebsocketOptions(node)
		if path != "" {
			query.Set("path", path)
		}
		if host != "" {
			query.Set("host", host)
		}
	}
}

func shareWebsocketOptions(node *subscription.Node) (string, string) {
	ws, _ := node.ClashOpts["ws-opts"].(map[string]any)
	path, _ := ws["path"].(string)
	headers, _ := ws["headers"].(map[string]any)
	for key, value := range headers {
		if strings.EqualFold(key, "Host") {
			host, _ := value.(string)
			return path, host
		}
	}
	return path, ""
}

func shareQuerySuffix(query url.Values) string {
	if len(query) == 0 {
		return ""
	}
	return "?" + query.Encode()
}
