package configgen

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// Config contains secrets. Only Nodes is suitable for sharing with the scheduler.
type Config struct {
	YAML []byte `json:"-"`
	// LiveYAML is transient. Never persist it as the cold-start file.
	LiveYAML []byte `json:"-"`
	Nodes    []Node
}

type fields = map[string]any

func Compile(raw []byte, o Options) (Config, error) {
	return CompileRefresh(raw, o, Node{})
}

// CompileRefresh produces a separate live copy only when the already verified
// outbound survives byte-for-byte. The durable file always starts on REJECT.
func CompileRefresh(raw []byte, o Options, prior Node) (Config, error) {
	if err := o.validate(); err != nil {
		return Config{}, err
	}
	rules, err := makeRules(o.Processes)
	if err != nil {
		return Config{}, err
	}
	proxies, nodes, err := importNodes(raw, o)
	if err != nil {
		return Config{}, err
	}
	names := make([]string, len(nodes))
	for i, n := range nodes {
		names[i] = n.Name
	}
	groups, listeners := routes(o, names)
	// No top-level keys from the subscription are merged into this map.
	policy := fields{
		"mixed-port": o.MixedPort, "bind-address": "127.0.0.1", "allow-lan": false,
		"external-controller": o.Controller(), "secret": o.Secret,
		"mode": "rule", "log-level": "info", "find-process-mode": "strict",
		"disable-keep-alive": false, "keep-alive-idle": 30, "keep-alive-interval": 15,
		"unified-delay": true, "tcp-concurrent": true, "geo-auto-update": false,
		"profile": fields{"store-selected": false, "store-fake-ip": false},
		"hosts":   fields{"localhost": []string{"127.0.0.1", "::1"}},
		"dns":     dns(),
		"tun": fields{
			"enable": o.Mode == TUN, "stack": "mixed", "auto-route": true, "auto-detect-interface": true,
			"dns-hijack":            []string{"any:53", "tcp://any:53"},
			"route-exclude-address": []string{"127.0.0.0/8", "::1/128"},
		},
		"proxies": proxies, "proxy-groups": groups, "listeners": listeners, "rules": rules,
	}
	data, err := yaml.Marshal(policy)
	if err != nil {
		return Config{}, errors.New("cannot encode runtime configuration")
	}
	cfg := Config{YAML: data, Nodes: nodes}
	if slices.Contains(nodes, prior) {
		groups[0]["default-selected"] = prior.Name
		cfg.LiveYAML, err = yaml.Marshal(policy)
		if err != nil {
			return Config{}, errors.New("cannot encode refreshed routing policy")
		}
	}
	return cfg, nil
}

func routes(o Options, names []string) ([]fields, []fields) {
	// Disable selection caching and start blocked on every cold start. Only
	// a verified scheduler decision can move this selector off REJECT.
	groups := []fields{{
		"name": AIGroup, "type": "select", "proxies": append([]string{Blocked}, names...),
		"default-selected": Blocked, "empty-fallback": Blocked,
	}}
	listeners := make([]fields, 0, ProbeCount)
	for i, lane := range o.Lanes() {
		groups = append(groups, fields{"name": lane.Group, "type": "select", "proxies": names, "hidden": i != 0, "empty-fallback": Blocked})
		listeners = append(listeners, fields{
			"name": fmt.Sprintf("probe-%d", i+1), "type": "http", "listen": "127.0.0.1",
			"port": o.ProbeBase + i, "proxy": lane.Group,
			"users": []fields{{"username": "probe", "password": lane.Password}},
		})
	}
	daily := fields{"name": DailyGroup, "type": "select", "proxies": names}
	if !o.ManualDaily {
		daily["type"] = "url-test"
		daily["url"] = "https://cp.cloudflare.com/generate_204"
		daily["interval"] = 900
		daily["lazy"] = true
		daily["tolerance"] = 100
	}
	return append(groups, daily), listeners
}

func dns() fields {
	upstream := []string{"https://1.1.1.1/dns-query", "https://223.5.5.5/dns-query"}
	return fields{
		"enable": true, "enhanced-mode": "fake-ip", "fake-ip-range": "198.18.0.1/16",
		"use-hosts": true, "use-system-hosts": true, "prefer-h3": false,
		"fake-ip-filter":     []string{"localhost", "+.localhost", "*.local", "+.local", "*.lan", "+.lan", "127.*.*.*", "::1", "+.msftconnecttest.com", "+.msftncsi.com"},
		"default-nameserver": upstream, "nameserver": upstream, "proxy-server-nameserver": upstream,
		"nameserver-policy": fields{"+.local": "system", "+.lan": "system"},
	}
}

func makeRules(extra []string) ([]string, error) {
	rules := []string{
		"IP-CIDR,127.0.0.0/8,DIRECT,no-resolve", "IP-CIDR6,::1/128,DIRECT,no-resolve",
		"DOMAIN,localhost,DIRECT,no-resolve", "DOMAIN-SUFFIX,localhost,DIRECT",
	}
	for _, domain := range []string{"chatgpt.com", "openai.com", "oaistatic.com", "googleapis.com", "google.com", "gstatic.com"} {
		rules = append(rules, "AND,((NETWORK,UDP),(DST-PORT,443),(DOMAIN-SUFFIX,"+domain+")),REJECT")
	}
	if len(extra) > 64 {
		return nil, errors.New("at most 64 extra process names are supported")
	}
	seen := map[string]bool{}
	for _, name := range append([]string{"Antigravity.exe", "antigravity.exe"}, extra...) {
		if !plain(name) || !utf8.ValidString(name) || len(name) > 255 || len(name) <= 4 ||
			!strings.EqualFold(name[len(name)-4:], ".exe") || strings.ContainsAny(name, `\/:,;()<>"|?*`) {
			return nil, errors.New("invalid process: use an .exe basename without rule separators")
		}
		if !seen[name] {
			rules = append(rules, "PROCESS-NAME,"+name+","+AIGroup)
			seen[name] = true
		}
	}
	for _, domain := range []string{"generativelanguage.googleapis.com", "aistudio.google.com", "gemini.google.com", "antigravity.google", "antigravity.google.com", "accounts.google.com"} {
		rules = append(rules, "DOMAIN,"+domain+","+AIGroup)
	}
	for _, domain := range []string{"chatgpt.com", "openai.com", "oaistatic.com", "oaiusercontent.com", "claude.ai", "claude.com", "anthropic.com", "claudeusercontent.com", "googleapis.com"} {
		rules = append(rules, "DOMAIN-SUFFIX,"+domain+","+AIGroup)
	}
	return append(rules, "MATCH,"+DailyGroup), nil
}
