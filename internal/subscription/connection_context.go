package subscription

import (
	"fmt"
	"net"
	"strings"
)

// CompileConnectionContext makes declared hosts local to one connection.
// It does not perform DNS resolution or mutate the source node.
func CompileConnectionContext(node *Node, hosts map[string]string) (*Node, error) {
	if node == nil {
		return nil, fmt.Errorf("missing node connection")
	}
	if err := validateSelfContainedOptions(node.ClashOpts); err != nil {
		return nil, err
	}
	copy := CloneNode(node)
	server, err := resolveDeclaredHost(node.Server, hosts)
	if err != nil {
		return nil, err
	}
	if server == node.Server {
		return copy, nil
	}
	copy.Server, copy.RawLink = server, ""
	if copy.TLS && copy.SNI == "" {
		copy.SNI = node.Server
		if copy.Network == "grpc" && copy.GrpcAuthority != "" {
			copy.SNI = copy.GrpcAuthority
		}
	}
	if err := preserveMappedTransport(copy, node.Server); err != nil {
		return nil, err
	}
	return copy, nil
}

func resolveDeclaredHost(server string, hosts map[string]string) (string, error) {
	seen := make(map[string]bool)
	current := server
	for {
		key := strings.TrimSuffix(strings.ToLower(current), ".")
		if seen[key] {
			return "", fmt.Errorf("cyclic node host mapping")
		}
		seen[key] = true
		next, ok, err := declaredHostValue(key, hosts)
		if err != nil {
			return "", err
		}
		if !ok {
			return current, nil
		}
		if !validMappedHost(next) {
			return "", fmt.Errorf("node host mapping has an invalid target")
		}
		current = next
	}
}

func declaredHostValue(host string, hosts map[string]string) (string, bool, error) {
	var matched, value, exact string
	exactMatch := false
	for raw, target := range hosts {
		key := strings.TrimSuffix(strings.ToLower(raw), ".")
		if key == host {
			if exactMatch && exact != target {
				return "", false, fmt.Errorf("ambiguous node host mapping")
			}
			exact, exactMatch = target, true
		}
		if strings.HasPrefix(key, "*.") || strings.HasPrefix(key, "+.") {
			suffix := key[1:]
			match := strings.HasSuffix(host, suffix) || (key[0] == '+' && host == key[2:])
			if match && len(key) == len(matched) && value != target {
				return "", false, fmt.Errorf("ambiguous node host mapping")
			}
			if match && len(key) > len(matched) {
				matched, value = key, target
			}
		}
	}
	if exactMatch {
		return exact, true, nil
	}
	return value, matched != "", nil
}

func validMappedHost(host string) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	return host != "" && !strings.ContainsAny(host, " /\\:\t\r\n")
}

func preserveMappedTransport(node *Node, original string) error {
	switch node.Network {
	case "", "tcp", "grpc":
	case "ws", "httpupgrade":
		if node.ClashOpts == nil {
			node.ClashOpts = make(map[string]any)
		}
		key := "ws-opts"
		if node.Network == "httpupgrade" {
			key = "http-upgrade-opts"
		}
		opts := ensureConnectionMap(node.ClashOpts, key)
		headers := ensureConnectionMap(opts, "headers")
		if _, exists := headers["Host"]; !exists {
			headers["Host"] = original
		}
	case "h2", "http":
		if node.ClashOpts == nil {
			node.ClashOpts = make(map[string]any)
		}
		opts := ensureConnectionMap(node.ClashOpts, node.Network+"-opts")
		if _, exists := opts["host"]; !exists {
			opts["host"] = []string{original}
		}
	default:
		return fmt.Errorf("host mapping cannot be compiled for this transport")
	}
	return nil
}

func ensureConnectionMap(parent map[string]any, key string) map[string]any {
	if child, ok := parent[key].(map[string]any); ok {
		return child
	}
	child := make(map[string]any)
	parent[key] = child
	return child
}
