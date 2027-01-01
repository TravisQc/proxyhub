package subscription

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

const connectionConfigVersion = 1

// CanonicalConnectionConfig includes credentials. Never expose it in a DTO or log.
func CanonicalConnectionConfig(node *Node) ([]byte, error) {
	opts, err := ConnectionOptions(node)
	if err != nil {
		return nil, err
	}
	if node.Server == "" || node.Port < 1 || node.Port > 65535 {
		return nil, fmt.Errorf("invalid node connection address")
	}
	if err := validateSelfContainedOptions(opts); err != nil {
		return nil, err
	}
	normalizeConnectionDefaults(opts)
	data := struct {
		Version    int            `json:"version"`
		Connection map[string]any `json:"connection"`
		Retained   map[string]any `json:"retained,omitempty"`
		Authority  string         `json:"grpc_authority,omitempty"`
	}{connectionConfigVersion, opts, node.ShareOptions, ""}
	if node.Network == "grpc" {
		data.Authority = node.GrpcAuthority
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("encode canonical node connection")
	}
	return encoded, nil
}

// ConnectionFingerprint is an internal deduplication key, never a public node ID.
func ConnectionFingerprint(node *Node) (string, error) {
	canonical, err := CanonicalConnectionConfig(node)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(canonical)
	return hex.EncodeToString(digest[:]), nil
}

func normalizeConnectionDefaults(opts map[string]any) {
	delete(opts, "name")
	if opts["network"] == "tcp" || opts["network"] == "" {
		delete(opts, "network")
	}
	if opts["tls"] == false {
		delete(opts, "tls")
	}
	switch opts["type"] {
	case "trojan", "anytls", "hysteria", "hysteria2", "tuic":
		delete(opts, "tls")
	}
}

func validateSelfContainedOptions(opts map[string]any) error {
	for key, value := range opts {
		if normalizeConnectionOptionKey(key) == "dialer-proxy" && value != nil && value != "" {
			return fmt.Errorf("node connection depends on an external proxy group")
		}
	}
	return nil
}

// CloneNode provides a private view without sharing mutable connection maps.
func CloneNode(node *Node) *Node {
	if node == nil {
		return nil
	}
	copy := *node
	copy.OriginIDs = append([]int64(nil), node.OriginIDs...)
	copy.ClashOpts = cloneConnectionMap(node.ClashOpts)
	copy.ShareOptions = cloneConnectionMap(node.ShareOptions)
	return &copy
}

func cloneConnectionMap(opts map[string]any) map[string]any {
	if opts == nil {
		return nil
	}
	return cloneConnectionValue(opts).(map[string]any)
}

func applyConnectionTransport(opts map[string]any, node *Node) {
	if node.Type == "vless" || node.Type == "vmess" {
		if node.SNI != "" {
			opts["servername"] = node.SNI
		}
		delete(opts, "sni")
	}
	if node.Network == "" || node.Network == "tcp" {
		delete(opts, "network")
	}
	// The typed fields are authoritative over parsed copies of common options.
	if !node.TLS && node.RealityPublicKey == "" {
		delete(opts, "tls")
	}
	opts["type"] = strings.ToLower(node.Type)
}
