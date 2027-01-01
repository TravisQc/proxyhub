package subscription

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// retainShareConnectionOptions preserves connection data outside the typed model.
func retainShareConnectionOptions(node *Node, raw string) error {
	if node.Type == "vmess" {
		return retainVMessOptions(node, strings.TrimPrefix(raw, "vmess://"))
	}
	queryText := ""
	if index := strings.IndexByte(raw, '?'); index >= 0 {
		queryText = strings.SplitN(raw[index+1:], "#", 2)[0]
	}
	query, err := url.ParseQuery(strings.ReplaceAll(queryText, ";", "%3B"))
	if err != nil {
		return fmt.Errorf("invalid node connection options")
	}
	applyShareTransport(node, query)
	known := " type security sni servername flow pbk sid fp serviceName authority host path plugin insecure allowInsecure alpn "
	for key, values := range query {
		if strings.Contains(known, " "+key+" ") {
			continue
		}
		if key == "encryption" && len(values) == 1 && values[0] == "none" {
			continue
		}
		if node.ShareOptions == nil {
			node.ShareOptions = make(map[string]any)
		}
		node.ShareOptions[key] = append([]string(nil), values...)
	}
	return nil
}

func applyShareTransport(node *Node, query url.Values) {
	if network := query.Get("type"); network != "" {
		node.Network = network
	}
	if node.SNI == "" {
		node.SNI = query.Get("sni")
		if node.SNI == "" {
			node.SNI = query.Get("servername")
		}
	}
	if node.Network == "grpc" {
		node.GrpcServiceName = query.Get("serviceName")
		node.GrpcAuthority = query.Get("authority")
		if node.GrpcAuthority == "" {
			node.GrpcAuthority = query.Get("host")
		}
	}
	applyShareWS(node, query.Get("path"), query.Get("host"))
	if alpn := query.Get("alpn"); alpn != "" {
		if node.ClashOpts == nil {
			node.ClashOpts = make(map[string]any)
		}
		node.ClashOpts["alpn"] = strings.Split(alpn, ",")
	}
}

func applyShareWS(node *Node, path, host string) {
	if node.Network != "ws" {
		return
	}
	if path == "" && host == "" {
		return
	}
	if node.ClashOpts == nil {
		node.ClashOpts = make(map[string]any)
	}
	ws := ensureConnectionMap(node.ClashOpts, "ws-opts")
	if path != "" {
		ws["path"] = path
	}
	if host != "" {
		ensureConnectionMap(ws, "headers")["Host"] = host
	}
}

func retainVMessOptions(node *Node, encoded string) error {
	var data []byte
	var err error
	for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.RawURLEncoding} {
		data, err = encoding.DecodeString(encoded)
		if err == nil {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("invalid vmess connection encoding")
	}
	var opts map[string]any
	if err := json.Unmarshal(data, &opts); err != nil {
		return fmt.Errorf("invalid vmess connection options")
	}
	applyShareWS(node, clashString(opts, "path"), clashString(opts, "host"))
	node.SNI = clashString(opts, "sni")
	if cipher := clashString(opts, "scy"); cipher != "" {
		node.Cipher = cipher
	}
	for _, key := range strings.Fields("v ps add port id aid net tls host path sni scy") {
		delete(opts, key)
	}
	if opts["type"] == "none" {
		delete(opts, "type")
	}
	if len(opts) > 0 {
		node.ShareOptions = opts
	}
	return nil
}
