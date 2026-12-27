package configgen

import (
	"bytes"
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const sample = `
external-controller: 0.0.0.0:7777
secret: from-untrusted-subscription
rules: [MATCH,DIRECT]
proxy-groups: [{name: intruder, type: select, proxies: [DIRECT]}]
proxy-providers: {intruder: {type: http, url: "https://example.invalid"}}
allow-lan: true
external-ui: malicious-ui
dns: {enable: false}
tun: {enable: true}
listeners: [{name: untrusted}]
proxies:
  - {name: "US / 01", type: http, server: example.invalid, port: 1111}
  - name: "节点 😊"
    type: vmess
    server: example.invalid
    port: "443"
    network: ws
    ws-opts:
      path: /foo
      headers: {Host: "foo.invalid"}
`

func TestCompilerBuildsPolicyFromScratch(t *testing.T) {
	o := Defaults()
	o.Processes = []string{"Agent Helper.exe", "Agent Helper.exe"}
	for _, mode := range []Mode{System, TUN} {
		o.Mode = mode
		c, err := Compile([]byte(sample), o)
		if err != nil {
			t.Fatal(err)
		}
		for _, unsafe := range []string{"from-untrusted", "intruder", "malicious-ui", "untrusted", "0.0.0.0:7777", "MATCH,DIRECT"} {
			if bytes.Contains(c.YAML, []byte(unsafe)) {
				t.Fatal("subscription policy leaked", unsafe)
			}
		}
		var doc fields
		if err = yaml.Unmarshal(c.YAML, &doc); err != nil {
			t.Fatal(err)
		}
		for k, want := range (fields{"allow-lan": false, "mode": "rule", "external-controller": o.Controller(), "secret": o.Secret, "disable-keep-alive": false, "keep-alive-idle": 30, "keep-alive-interval": 15, "unified-delay": true, "tcp-concurrent": true, "find-process-mode": "strict"}) {
			if doc[k] != want {
				t.Errorf("unexpected %s", k)
			}
		}
		if doc["profile"].(fields)["store-selected"] != false {
			t.Fatal("Mihomo selection cache enabled")
		}
		tun := doc["tun"].(fields)
		if tun["enable"] != (mode == TUN) || tun["stack"] != "mixed" || !reflect.DeepEqual(tun["route-exclude-address"], []any{"127.0.0.0/8", "::1/128"}) {
			t.Error("tun protection")
		}
		dns := doc["dns"].(fields)
		filter := dns["fake-ip-filter"].([]any)
		for _, v := range []string{"localhost", "*.local", "*.lan", "127.*.*.*"} {
			if !slices.Contains(filter, any(v)) {
				t.Errorf("missing exemption %q", v)
			}
		}
		if dns["enhanced-mode"] != "fake-ip" || dns["enable"] != true {
			t.Error("unexpected DNS mode")
		}
		p := doc["proxies"].([]any)
		if len(p) != 2 || p[1].(fields)["ws-opts"].(fields)["headers"].(fields)["Host"] != "foo.invalid" {
			t.Fatal("node options lost")
		}
		groups := map[string]fields{}
		for _, g := range doc["proxy-groups"].([]any) {
			m := g.(fields)
			groups[m["name"].(string)] = m
		}
		ai := groups[AIGroup]
		if ai["type"] != "select" || ai["default-selected"] != Blocked || !reflect.DeepEqual(ai["proxies"], []any{Blocked, "US / 01", "节点 😊"}) {
			t.Fatal("unsafe AI defaults")
		}
		if groups[DailyGroup]["type"] != "url-test" || groups[DailyGroup]["lazy"] != true {
			t.Error("wrong daily policy")
		}
		listeners := doc["listeners"].([]any)
		if len(listeners) != ProbeCount {
			t.Fatal("missing listeners")
		}
		for i, l := range o.Lanes() {
			g := groups[l.Group]
			m := listeners[i].(fields)
			if g["type"] != "select" || g["interval"] != nil || !reflect.DeepEqual(g["proxies"], []any{"US / 01", "节点 😊"}) {
				t.Error("incorrect probe group")
			}
			if m["listen"] != "127.0.0.1" || m["proxy"] != l.Group || m["port"] != o.ProbeBase+i || m["users"].([]any)[0].(fields)["password"] != o.ProbePassword {
				t.Error("insecure probe listener")
			}
		}
		rules := doc["rules"].([]any)
		if !reflect.DeepEqual(rules[:3], []any{"IP-CIDR,127.0.0.0/8,DIRECT,no-resolve", "IP-CIDR6,::1/128,DIRECT,no-resolve", "DOMAIN,localhost,DIRECT,no-resolve"}) {
			t.Fatal("loopback must match first")
		}
		for i, d := range []string{"chatgpt.com", "openai.com", "oaistatic.com", "googleapis.com", "google.com", "gstatic.com"} {
			if rules[4+i] != "AND,((NETWORK,UDP),(DST-PORT,443),(DOMAIN-SUFFIX,"+d+")),REJECT" {
				t.Error("missing udp guard for", d)
			}
		}
		for _, v := range []string{"PROCESS-NAME,Antigravity.exe", "PROCESS-NAME,antigravity.exe", "PROCESS-NAME,Agent Helper.exe", "DOMAIN,generativelanguage.googleapis.com", "DOMAIN,gemini.google.com", "DOMAIN,aistudio.google.com", "DOMAIN-SUFFIX,anthropic.com", "DOMAIN-SUFFIX,claude.ai", "DOMAIN-SUFFIX,googleapis.com", "DOMAIN-SUFFIX,openai.com"} {
			if slices.Index(rules, any(v+","+AIGroup)) < 10 {
				t.Errorf("missing or misplaced %s", v)
			}
		}
		if rules[len(rules)-1] != "MATCH,"+DailyGroup {
			t.Error("wrong fallback")
		}
	}
}

func TestUnsafeInput(t *testing.T) {
	o := Defaults()
	for _, p := range []string{"bad.exe,REJECT", "anything\nx.exe", "x.cmd", "../q.exe", "path\\extra.exe", "*.exe"} {
		o.Processes = []string{p}
		if _, err := Compile([]byte(sample), o); err == nil {
			t.Error("process accepted", p)
		}
	}
	o.Processes = nil
	for _, input := range []string{
		"not yaml: [private-value", "proxies: []", sample + "\n---\nproxies: []",
		"proxies: [{name: DIRECT,type: http,server: a,port: 1}]",
		"proxies: [{name: AI-逐节点测速池-4,type: http,server: a,port: 1}]",
		"proxies: [{name: x,type: direct,server: a,port: 1}]",
		"proxies: [{name: x,type: http,server: a,port: 0}]",
		"proxies: [{name: x,type: http,server: a,port: 65536}]",
		"proxies: [{name: x,type: http,server: a,port: 1, DIALER_PROXY: DIRECT}]",
		"proxies: [{name: x,type: http,server: a,port: 1, private_key: private-value}]",
		"proxies: [{name: x,type: http,server: a,port: 1, tls-opts: {Certificate: private-value}}]",
		strings.Replace(sample, "节点 😊", "US / 01", 1),
	} {
		if _, err := Compile([]byte(input), o); err == nil || strings.Contains(err.Error(), "private-value") {
			t.Error("unsafe input or diagnostic")
		}
	}
	for _, edit := range []func(*Options){
		func(o *Options) { o.ProbeBase = 65533 }, func(o *Options) { o.Secret = "" }, func(o *Options) { o.ControllerPort = o.MixedPort }, func(o *Options) { o.MixedPort = 17890 }, func(o *Options) { o.Mode = "typo" }, func(o *Options) { o.ProbePassword = o.Secret },
	} {
		opts := Defaults()
		edit(&opts)
		if _, err := Compile([]byte(sample), opts); err == nil {
			t.Fatal("bad options accepted")
		}
	}
}

type failedCheck struct{}

func (failedCheck) Check(context.Context, string) error { return errors.New("rejected") }

func TestRejectedCandidateRemoved(t *testing.T) {
	dir := t.TempDir()
	c, err := Compile([]byte(sample), Defaults())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Stage(t.Context(), dir, failedCheck{}); err == nil {
		t.Fatal("no validation")
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatal("leaked candidate")
	}
}
