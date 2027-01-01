package subscription

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// 本文件实现 spec #64(issue #65)的 Clash YAML 内容嗅探与 proxies 解析。
// 嗅探与 query 参数/Content-Type/文件名无关:DecodeSubscription 之后、行解析之前,
// 内容按 YAML 解析为顶层 map 且 proxies 键为非空列表即命中 YAML 模式;base64 链接
// 列表在该探测下是 yaml 标量(非 map),天然落空回落行解析老路。字段只映射 Node
// 模型已有字段,未知键静默忽略,未知 type 跳过并计入解析失败(与行解析容错语义一致)。

// parseClashYAML 尝试将订阅内容按 Clash YAML 解析;ok=false 表示嗅探未命中,
// 调用方须回落既有行解析(逐字节零回归)。
//
// 用 yaml.Node 解码而非 map:节点自带源行号,失败明细的 LineFailure.Line
// 才能守住"原文 1 起始行号"的字段契约(手动粘贴入口前端按编辑器行号展示)。
func parseClashYAML(content, source string) (*ParseResult, bool) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(content), &doc); err != nil {
		return nil, false // 标量/非法 YAML:链接列表形态,走老路
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, false // 顶层不是 map(链接列表是标量):不命中
	}
	root := doc.Content[0]

	var proxiesNode *yaml.Node
	var hostsNode *yaml.Node
	for i := 0; i+1 < len(root.Content); i += 2 {
		switch root.Content[i].Value {
		case "proxies":
			proxiesNode = root.Content[i+1]
		case "hosts":
			hostsNode = root.Content[i+1]
		}
	}
	if proxiesNode == nil || proxiesNode.Kind != yaml.SequenceNode {
		return nil, false // 无 proxies 键或空列表:不命中
	}

	result := &ParseResult{}
	result.Hosts = parseClashHosts(hostsNode, result)
	validHosts := result.ParseFailures == 0
	for _, item := range proxiesNode.Content {
		// 失败计数口径与行解析一致;Line 取 YAML 节点的真实源行号
		result.TotalLines++
		var m map[string]any
		if err := item.Decode(&m); err != nil || m == nil {
			result.addClashFailure(item.Line, "proxy item is not a map")
			continue
		}
		node, err := clashProxyToNode(m, source)
		if err != nil {
			result.addClashFailure(item.Line, err.Error())
			continue
		}
		// 元数据伪节点过滤复用行解析同一管道(isMetadataName),不发明第二套
		if isMetadataName(node.Name) {
			continue
		}
		if !validHosts {
			result.addClashFailure(item.Line, "node host context is invalid")
			continue
		}
		node, err = CompileConnectionContext(node, result.Hosts)
		if err != nil {
			result.addClashFailure(item.Line, err.Error())
			continue
		}
		// YAML 来源节点没有原始分享链接,RawLink 保持空(spec #64 决策:
		// share-uri 端点走既有回退重建)。去重由调用方 DedupeByNodeKey 管道完成。
		result.Nodes = append(result.Nodes, node)
	}
	result.ValidSnapshot = len(result.Nodes) > 0 || result.ParseFailures == 0
	return result, true
}

// addClashFailure 计入一次解析失败,明细条数上限与行解析同(maxLineFailures)。
func (r *ParseResult) addClashFailure(line int, reason string) {
	r.ParseFailures++
	if len(r.Failures) < maxLineFailures {
		r.Failures = append(r.Failures, LineFailure{Line: line, Reason: reason})
	}
}

// parseClashHosts 捕获上游顶层 hosts 映射(issue #116):标量键→标量值原样收集。
// hosts 缺失返回 nil;不是 map 或条目非标量时计入解析失败(与 proxies 容错口径
// 一致),不阻断导入。值统一按标量文本取(域名或 IP 字符串)。
// 条目数封顶 maxClashHosts:恶意/故障上游的单次拉取不应膨胀机场行与每次渲染
// 的合并成本(pre-push L2),溢出计一次解析失败并截断。
func parseClashHosts(node *yaml.Node, result *ParseResult) map[string]string {
	if node == nil {
		return nil
	}
	if node.Kind != yaml.MappingNode {
		result.addClashFailure(node.Line, "hosts is not a map")
		return nil
	}
	hosts := make(map[string]string, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		if len(hosts) >= maxClashHosts {
			result.addClashFailure(node.Line, "hosts exceeds entry limit")
			break
		}
		k, v := node.Content[i], node.Content[i+1]
		if k.Kind != yaml.ScalarNode || v.Kind != yaml.ScalarNode {
			result.addClashFailure(k.Line, "hosts entry is not a scalar mapping")
			continue
		}
		hosts[k.Value] = v.Value
	}
	if len(hosts) == 0 {
		return nil
	}
	return hosts
}

// maxClashHosts 上游 hosts 条目数上限(pre-push L2)。
const maxClashHosts = 256

// clashProxyToNode 将单个 Clash proxy map 映射为 Node。
// 支持 Clash/mihomo 全部常见代理协议,并把清洗后的原始配置保留到 Node.ClashOpts,
// 确保 http/socks5/hysteria/hysteria2/tuic 以及 ws-opts 等参数在生成与检测时保真。
func clashProxyToNode(m map[string]any, source string) (*Node, error) {
	typ := strings.ToLower(strings.TrimSpace(clashString(m, "type")))
	switch typ {
	case "vmess", "vless", "trojan", "ss", "ssr", "anytls",
		"http", "socks5", "hysteria", "hysteria2", "tuic",
		"wireguard", "snell", "ssh", "mieru", "shadowquic",
		"sudoku", "masque", "trusttunnel", "openvpn":
		// 支持的代理协议
	default:
		return nil, fmt.Errorf("unsupported protocol %q", typ)
	}

	server := clashString(m, "server")
	port := clashInt(m["port"])
	if server == "" || port <= 0 {
		return nil, fmt.Errorf("invalid server or port")
	}

	sni := clashString(m, "sni")
	if sni == "" {
		sni = clashString(m, "servername")
	}

	node := &Node{
		Name:            clashString(m, "name"),
		Type:            typ,
		Server:          server,
		Port:            port,
		Source:          source,
		Network:         clashString(m, "network"),
		TLS:             clashBool(m["tls"]),
		SNI:             sni,
		Insecure:        clashBoolByNormalizedKey(m, "skip-cert-verify"),
		GrpcServiceName: clashNestedString(m, "grpc-opts", "grpc-service-name"),
		ClashOpts:       sanitizeClashOpts(m, typ, server, port),
	}
	if node.Network == "grpc" {
		node.GrpcAuthority = clashNestedString(m, "grpc-opts", "authority")
	}

	switch typ {
	case "vmess":
		node.UUID = clashString(m, "uuid")
		node.AlterID = clashInt(m["alterId"])
		node.Cipher = clashString(m, "cipher")
	case "vless":
		node.UUID = clashString(m, "uuid")
		node.Flow = clashString(m, "flow")
		node.ClientFingerprint = clashString(m, "client-fingerprint")
		node.RealityPublicKey = clashNestedString(m, "reality-opts", "public-key")
		node.RealityShortID = clashNestedString(m, "reality-opts", "short-id")
	case "trojan", "anytls":
		node.Password = clashString(m, "password")
		// trojan/anytls 协议本身基于 TLS,与行解析(parseTrojanNode/parseAnyTLSNode
		// 恒置 true)对齐,Clash 配置通常不重复声明 tls 键
		node.TLS = true
	case "ss":
		node.Cipher = clashString(m, "cipher")
		node.Password = clashString(m, "password")
		node.Plugin, node.PluginOpts = clashSSPlugin(m)
	case "ssr":
		node.Cipher = clashString(m, "cipher")
		node.Password = clashString(m, "password")
	case "http", "socks5":
		node.Password = clashString(m, "password")
	case "hysteria":
		node.Password = clashString(m, "auth-str")
		if node.Password == "" {
			node.Password = clashString(m, "auth_str")
		}
		if node.Password == "" {
			node.Password = clashString(m, "password")
		}
		node.TLS = true
	case "hysteria2":
		node.Password = clashString(m, "password")
		node.TLS = true
	case "tuic":
		node.UUID = clashString(m, "uuid")
		node.Password = clashString(m, "password")
		node.TLS = true
	default:
		node.Password = clashString(m, "password")
		node.UUID = clashString(m, "uuid")
	}
	return node, nil
}

// sanitizeClashOpts 复制 Clash proxy map 并剔除 name、nil 值(如 password: null)与
// 非代理元信息字段,规范化 type/server/port,确保后续序列化与 mihomo 解析稳定。
func sanitizeClashOpts(m map[string]any, typ, server string, port int) map[string]any {
	opts := make(map[string]any, len(m))
	for k, v := range m {
		if k == "name" || v == nil {
			continue
		}
		opts[k] = sanitizeClashValue(v)
	}
	opts["type"] = typ
	opts["server"] = server
	opts["port"] = port
	return opts
}

// normalizeClashKey 归一化 Clash 选项键名(与 mihomo structure.Decoder 的
// DefaultKeyReplacer("_ -> -") + EqualFold 保持一致)。
func normalizeClashKey(k string) string {
	return strings.ToLower(strings.ReplaceAll(k, "_", "-"))
}

// clashBoolByNormalizedKey 按归一化键名读取布尔选项(兼容 skip_cert_verify / Skip-Cert-Verify 等变体)。
func clashBoolByNormalizedKey(m map[string]any, want string) bool {
	for k, v := range m {
		if normalizeClashKey(k) == want && clashBool(v) {
			return true
		}
	}
	return false
}

// sanitizeClashValue 递归清理嵌套 map 中的 nil 项,并把 yaml.v3 可能产出的
// map[any]any 统一转为 map[string]any,保证 JSON 序列化与 mihomo 解码一致。
func sanitizeClashValue(v any) any {
	switch tv := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(tv))
		for k, val := range tv {
			if val == nil {
				continue
			}
			out[k] = sanitizeClashValue(val)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(tv))
		for k, val := range tv {
			if val == nil {
				continue
			}
			out[fmt.Sprint(k)] = sanitizeClashValue(val)
		}
		return out
	case []any:
		out := make([]any, 0, len(tv))
		for _, elem := range tv {
			if elem == nil {
				continue
			}
			out = append(out, sanitizeClashValue(elem))
		}
		return out
	default:
		return v
	}
}

// clashSSPlugin 将 Clash ss 插件字段映射为 SIP002 形态,与 parseShadowsocksNode
// 产出对齐:plugin=obfs + plugin-opts{mode,host} -> ("simple-obfs", "obfs=<mode>;obfs-host=<host>")。
func clashSSPlugin(m map[string]any) (string, string) {
	plugin := clashString(m, "plugin")
	if plugin == "" {
		return "", ""
	}
	opts, _ := m["plugin-opts"].(map[string]any)
	if plugin == "obfs" {
		var parts []string
		if mode := clashString(opts, "mode"); mode != "" {
			parts = append(parts, "obfs="+mode)
		}
		if host := clashString(opts, "host"); host != "" {
			parts = append(parts, "obfs-host="+host)
		}
		return "simple-obfs", strings.Join(parts, ";")
	}
	// 其他插件(v2ray-plugin 等):保留插件名,opts 按 k=v 展开(排序保证确定性)
	keys := make([]string, 0, len(opts))
	for k := range opts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%v", k, opts[k]))
	}
	return plugin, strings.Join(parts, ";")
}

// clashString 读取 map 字符串字段;缺失或类型不符返回空串(未知键静默忽略)。
func clashString(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

// clashNestedString 读取嵌套 map 的字符串字段(如 reality-opts.public-key)。
func clashNestedString(m map[string]any, group, key string) string {
	sub, _ := m[group].(map[string]any)
	if sub == nil {
		return ""
	}
	return clashString(sub, key)
}

// clashInt 容错读取数字字段:YAML 端口/alterId 可能是 int 或字符串。
func clashInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case string:
		i, _ := strconv.Atoi(strings.TrimSpace(n))
		return i
	default:
		return 0
	}
}

// clashBool 容错读取布尔字段(skip-cert-verify/tls 等);
// YAML 1.1 风格的 yes/on 按字符串落入 any,一并识别。
func clashBool(v any) bool {
	switch b := v.(type) {
	case bool:
		return b
	case string:
		switch strings.ToLower(strings.TrimSpace(b)) {
		case "true", "yes", "on":
			return true
		}
		return false
	default:
		return false
	}
}
