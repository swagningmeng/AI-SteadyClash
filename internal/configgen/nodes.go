package configgen

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"

	"go.yaml.in/yaml/v3"
)

const MaxNodes = 2048

// Node identifies one complete upstream configuration, not just a display name.
// A replacement under the same name must pass screening again.
type Node struct {
	Name        string
	Protocol    string
	UDP         bool     // advertised by the subscription, not a probe result
	Fingerprint [32]byte `json:"-"`
}

func importNodes(raw []byte, opts Options) ([]map[string]any, []Node, error) {
	if len(raw) == 0 || len(raw) > MaxSourceBytes {
		return nil, nil, errors.New("subscription is empty or exceeds 4 MiB")
	}
	var sub struct {
		Proxies []map[string]any `yaml:"proxies"`
	}
	d := yaml.NewDecoder(bytes.NewReader(raw))
	// Decoder errors may expose subscription tokens or proxy credentials.
	if d.Decode(&sub) != nil || d.Decode(new(any)) != io.EOF {
		return nil, nil, errors.New("expected one valid Clash YAML document with a proxies list")
	}
	if len(sub.Proxies) == 0 || len(sub.Proxies) > MaxNodes {
		return nil, nil, fmt.Errorf("expected 1..%d inline proxies", MaxNodes)
	}
	seen := map[string]bool{"DIRECT": true, "GLOBAL": true, Blocked: true, "REJECT-DROP": true, "PASS": true, "PASS-RULE": true, "COMPATIBLE": true, AIGroup: true, DailyGroup: true}
	for _, l := range opts.Lanes() {
		seen[l.Group] = true
	}
	nodes := make([]Node, 0, len(sub.Proxies))
	for i, p := range sub.Proxies {
		name, _ := p["name"].(string)
		if !plain(name) || len(name) > 256 || seen[name] || seen[strings.ToUpper(name)] {
			return nil, nil, fmt.Errorf("proxy %d: missing, invalid, duplicate or reserved name", i+1)
		}
		seen[name] = true
		kind, _ := p["type"].(string)
		switch kind {
		case "ss", "ssr", "socks5", "http", "vmess", "vless", "snell", "trojan", "hysteria", "hysteria2", "wireguard", "tuic", "shadowquic", "gost-relay", "mieru", "anytls", "sudoku", "masque", "trusttunnel", "naive":
		default:
			return nil, nil, fmt.Errorf("proxy %d: unsupported outbound type", i+1)
		}
		if !safeOptions(p, kind, 0) {
			return nil, nil, fmt.Errorf("proxy %d: unsafe or unsupported proxy fields", i+1)
		}
		if kind != "wireguard" || p["peers"] == nil {
			server, _ := p["server"].(string)
			port, err := strconv.Atoi(fmt.Sprint(p["port"]))
			if !plain(server) || strings.ContainsAny(server, "/\\@ \t") || err != nil || port <= 0 || port > 65535 {
				return nil, nil, fmt.Errorf("proxy %d: invalid server or port", i+1)
			}
		}
		data, err := yaml.Marshal(p)
		if err != nil {
			return nil, nil, fmt.Errorf("proxy %d: cannot encode", i+1)
		}
		udp, _ := p["udp"].(bool)
		nodes = append(nodes, Node{Name: name, Protocol: kind, UDP: udp, Fingerprint: sha256.Sum256(data)})
	}
	return sub.Proxies, nodes, nil
}

func plain(s string) bool {
	return s != "" && strings.TrimSpace(s) == s && strings.IndexFunc(s, unicode.IsControl) < 0
}

// Mihomo's weak decoder matches keys ignoring case and replacing '_' with '-'.
// Do not let an imported node delegate to a different policy or load local keys.
func safeOptions(value any, kind string, depth int) bool {
	if depth > 20 {
		return false
	}
	switch v := value.(type) {
	case map[string]any:
		for key, x := range v {
			if !plain(key) {
				return false
			}
			k := strings.ReplaceAll(key, "_", "-")
			for _, blocked := range []string{"dialer-proxy", "interface-name", "routing-mark", "certificate", "ca", "ca-path", "private-key-path", "state-dir", "ip-rule", "ip-route"} {
				if strings.EqualFold(k, blocked) {
					return false
				}
			}
			if strings.EqualFold(k, "private-key") {
				if kind != "wireguard" && kind != "masque" {
					return false
				}
				key, _ := x.(string)
				b, err := base64.StdEncoding.DecodeString(key)
				if err != nil || len(b) != 32 {
					return false
				}
			}
			if !safeOptions(x, kind, depth+1) {
				return false
			}
		}
	case []any:
		for _, x := range v {
			if !safeOptions(x, kind, depth+1) {
				return false
			}
		}
	case nil, string, int, uint64, int64, float64, bool:
	default:
		return false
	}
	return true
}
