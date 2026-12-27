// Package tray provides a Windows notification-area icon and a native popup.
package tray

import (
	"strings"
	"unicode/utf16"
)

// State is safe to display. Regions contains only allowed ISO country codes,
// already ordered by user preference. An empty Locked means automatic selection.
type State struct {
	Current, Country, Status, Locked string
	Regions                          []string
	System, TUN, Ready               bool
}

// Menu callbacks run on the UI thread. Return quickly, queue any network
// operations elsewhere and call Update whenever the display changes.
type Menu struct {
	Snapshot func() State
	Action   func(string)
}

type item struct {
	label, action     string
	checked, disabled bool
}

var regionNames = map[string]string{
	"US": "美国", "SG": "新加坡", "JP": "日本", "TW": "台湾", "GB": "英国",
	"DE": "德国", "AU": "澳大利亚", "CA": "加拿大", "KR": "韩国", "FR": "法国",
}

func items(s State) []item {
	rows := []item{
		{label: "打开 AI-SteadyClash", action: "open"}, {label: "打开网页控制台", action: "web"}, {},
		{label: "自动合规区", action: "region:", checked: s.Locked == ""},
	}
	// Do not offer regions removed from the allowlist.
	for _, code := range s.Regions {
		label := strings.TrimSpace(regionNames[code] + " " + code)
		rows = append(rows, item{label: label, action: "region:" + code, checked: s.Locked == code})
	}
	return append(rows,
		item{},
		item{label: "⚡ 当前卡顿？立即换同区下一条", action: "next", disabled: !s.Ready || s.Current == "" || s.Current == "REJECT"},
		item{},
		item{label: "系统代理", action: "system", checked: s.System, disabled: !s.Ready && !s.System},
		item{label: "安全 TUN 模式", action: "tun", checked: s.TUN, disabled: !s.Ready && !s.TUN},
		item{},
		item{label: "退出 AI-SteadyClash", action: "quit"},
	)
}

func tooltip(s State) [128]uint16 {
	label := "AI-SteadyClash"
	if s.Current != "" && s.Current != "REJECT" {
		label = "当前锁定: [" + s.Country + "] " + s.Current
	}
	if s.Status == "" {
		s.Status = "等待配置"
	}
	var tip [128]uint16
	// Keep the status visible, even for long node names containing emoji.
	suffix := short(" | 状态: "+s.Status, 60)
	n := copy(tip[:], short(label, len(tip)-1-len(suffix)))
	copy(tip[n:], suffix)
	return tip
}

func short(s string, limit int) []uint16 {
	var out []uint16
	for _, r := range s {
		if r < 32 {
			r = ' '
		}
		out = utf16.AppendRune(out, r)
		if len(out) > limit {
			end := limit - 1
			if end > 0 && out[end-1] >= 0xd800 && out[end-1] <= 0xdbff {
				end--
			}
			return append(out[:end], '…')
		}
	}
	return out
}
