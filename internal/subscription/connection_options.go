package subscription

import (
	"fmt"
	"strings"
)

// ConnectionOptions returns a deep copy of the effective proxy configuration.
// Names, origins and user preferences never participate in connection identity.
func ConnectionOptions(node *Node) (map[string]any, error) {
	if node == nil {
		return nil, fmt.Errorf("missing node connection")
	}
	base := make(map[string]any, len(node.ClashOpts)+8)
	// 若节点来自 Clash YAML 且保留了完整参数,先深拷贝透传全部扩展字段(如 ws-opts/obfs/
	// alpn/username/auth-str 等),避免后续清理改动原 node.ClashOpts。
	for k, v := range node.ClashOpts {
		if k == "name" || v == nil {
			continue
		}
		base[k] = cloneConnectionValue(v)
	}
	base["server"] = node.Server
	base["port"] = node.Port

	// skip-cert-verify 统一以 node.Insecure 为准:无论顶层还是嵌套子表(plugin-opts/
	// obfs-opts/realm-opts/xhttp-opts 等),以及下划线/大小写变体(skip_cert_verify),
	// 当 node.Insecure==false 时一律递归剥离,防止绕过 TLS 证书校验。
	if node.Insecure {
		base["skip-cert-verify"] = true
	} else {
		stripNormalizedKeys(base, "skip-cert-verify")
	}

	switch node.Type {
	case "vmess":
		base["type"] = "vmess"
		base["uuid"] = node.UUID
		base["alterId"] = node.AlterID
		cipher := node.Cipher
		if cipher == "" {
			cipher = "auto"
		}
		base["cipher"] = cipher
		if node.Network != "" && node.Network != "tcp" {
			base["network"] = node.Network
		}
		if node.TLS {
			base["tls"] = true
		}
		// gRPC 传输选项(spec #72):serviceName → grpc-opts.grpc-service-name;
		// authority → servername(mihomo gun 传输的 Host 取自代理级 servername,
		// 见 mihomo adapter/outbound vless/vmess 的 gun.Config.Host = option.ServerName)。
		// reality 段的 servername(SNI)优先,这里只在未设时兜底。
		if node.Network == "grpc" {
			if node.GrpcServiceName != "" {
				ensureConnectionMap(base, "grpc-opts")["grpc-service-name"] = node.GrpcServiceName
			}
			if node.GrpcAuthority != "" {
				if _, ok := base["servername"]; !ok {
					base["servername"] = node.GrpcAuthority
				}
			}
		}
	case "vless":
		base["type"] = "vless"
		base["uuid"] = node.UUID
		if node.Network != "" && node.Network != "tcp" {
			base["network"] = node.Network
		}
		if node.TLS {
			base["tls"] = true
		}
		// gRPC 传输选项(与 vmess 分支同约定;authority → servername 兜底,
		// reality 段的 SNI 后写覆盖,优先保证 TLS 握手)
		if node.Network == "grpc" {
			if node.GrpcServiceName != "" {
				ensureConnectionMap(base, "grpc-opts")["grpc-service-name"] = node.GrpcServiceName
			}
			if node.GrpcAuthority != "" {
				if _, ok := base["servername"]; !ok {
					base["servername"] = node.GrpcAuthority
				}
			}
		}
		// reality 节点(spec #58 / issue #60):RealityPublicKey 非空即 reality,
		// 补齐 mihomo/Clash Meta 直连所需的完整 reality 配置。
		// 空值字段遵循本文件既有约定省略(fp 例外,缺省补 chrome)。
		if node.RealityPublicKey != "" {
			// reality-opts 必须配合 tls: true 才生效;强制写 true,
			// 与 v2ray/xray 两处强制 security=reality 的口径对齐,
			// 防止 pbk 非空但 TLS=false 的畸形节点在 clash 侧静默退化为明文。
			base["tls"] = true
			if node.Flow != "" {
				base["flow"] = node.Flow
			}
			if node.SNI != "" {
				base["servername"] = node.SNI
			}
			fp := node.ClientFingerprint
			if fp == "" {
				fp = "chrome"
			}
			base["client-fingerprint"] = fp
			realityOpts := ensureConnectionMap(base, "reality-opts")
			realityOpts["public-key"] = node.RealityPublicKey
			if node.RealityShortID != "" {
				realityOpts["short-id"] = node.RealityShortID
			}
			base["reality-opts"] = realityOpts
			base["udp"] = true
		}
	case "trojan":
		base["type"] = "trojan"
		base["password"] = node.Password
		if node.SNI != "" {
			base["sni"] = node.SNI
		}
	case "anytls":
		// AnyTLS 由 Clash.Meta/mihomo 支持；password 承载凭据，始终基于 TLS
		base["type"] = "anytls"
		base["password"] = node.Password
		if node.SNI != "" {
			base["sni"] = node.SNI
		}
	case "ss":
		base["type"] = "ss"
		base["cipher"] = node.Cipher
		base["password"] = node.Password
		base["udp"] = true
		if node.Plugin != "" {
			plugin, opts := connectionSSPlugin(node.Plugin, node.PluginOpts)
			base["plugin"] = plugin
			preserved, _ := base["plugin-opts"].(map[string]any)
			for key, value := range preserved {
				if _, exists := opts[key]; !exists {
					opts[key] = value
				}
			}
			if len(opts) > 0 {
				base["plugin-opts"] = opts
			}
		}
	case "http", "socks5":
		base["type"] = node.Type
		if node.TLS {
			base["tls"] = true
		}
		if node.SNI != "" {
			base["sni"] = node.SNI
		}
		if node.Password != "" {
			if _, ok := base["password"]; !ok {
				base["password"] = node.Password
			}
		}
	case "hysteria":
		base["type"] = "hysteria"
		if node.SNI != "" {
			if _, ok := base["sni"]; !ok {
				base["sni"] = node.SNI
			}
		}
		if node.Password != "" {
			if _, hasAuth := base["auth-str"]; !hasAuth {
				if _, hasAuthUnder := base["auth_str"]; !hasAuthUnder {
					base["auth-str"] = node.Password
				}
			}
		}
	case "hysteria2":
		base["type"] = "hysteria2"
		if node.Password != "" {
			base["password"] = node.Password
		}
		if node.SNI != "" {
			base["sni"] = node.SNI
		}
	case "tuic":
		base["type"] = "tuic"
		if node.UUID != "" {
			base["uuid"] = node.UUID
		}
		if node.Password != "" {
			base["password"] = node.Password
		}
		if node.SNI != "" {
			base["sni"] = node.SNI
		}
	case "ssr", "wireguard", "snell", "ssh", "mieru", "shadowquic", "sudoku", "masque", "trusttunnel", "openvpn":
		base["type"] = node.Type
		if node.Password != "" {
			if _, ok := base["password"]; !ok {
				base["password"] = node.Password
			}
		}
		if node.SNI != "" {
			if _, ok := base["sni"]; !ok {
				base["sni"] = node.SNI
			}
		}
	default:
		return nil, fmt.Errorf("unsupported type: %s", node.Type)
	}

	applyConnectionTransport(base, node)
	return base, nil
}

func normalizeConnectionOptionKey(k string) string {
	return strings.ToLower(strings.ReplaceAll(k, "_", "-"))
}

func cloneConnectionValue(v any) any {
	switch tv := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(tv))
		for k, val := range tv {
			out[k] = cloneConnectionValue(val)
		}
		return out
	case []any:
		out := make([]any, len(tv))
		for i, elem := range tv {
			out[i] = cloneConnectionValue(elem)
		}
		return out
	case []string:
		return append([]string(nil), tv...)
	default:
		return v
	}
}

func stripNormalizedKeys(v any, target string) {
	switch tv := v.(type) {
	case map[string]any:
		for k, val := range tv {
			if normalizeConnectionOptionKey(k) == target {
				delete(tv, k)
				continue
			}
			stripNormalizedKeys(val, target)
		}
	case []any:
		for _, elem := range tv {
			stripNormalizedKeys(elem, target)
		}
	}
}

// connectionSSPlugin 把 SIP002 plugin 串映射为 Clash 的 plugin/plugin-opts。
// simple-obfs/obfs-local -> obfs(obfs->mode, obfs-host->host, obfs-uri->path);
// v2ray-plugin -> v2ray-plugin(opts 键原样透传,裸标记如 tls 视为 true)。
func connectionSSPlugin(plugin, opts string) (string, map[string]any) {
	name := plugin
	switch plugin {
	case "simple-obfs", "obfs-local":
		name = "obfs"
	}

	m := map[string]any{}
	for _, kv := range strings.Split(opts, ";") {
		if kv == "" {
			continue
		}
		k, v, hasValue := strings.Cut(kv, "=")
		if plugin == "v2ray-plugin" {
			if !hasValue {
				m[k] = true // 裸标记,如 tls
				continue
			}
			m[k] = v
			continue
		}
		switch k {
		case "obfs":
			m["mode"] = v
		case "obfs-host":
			m["host"] = v
		case "obfs-uri":
			m["path"] = v
		default:
			if hasValue {
				m[k] = v
			} else {
				m[k] = true
			}
		}
	}
	return name, m
}
