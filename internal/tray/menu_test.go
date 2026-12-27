package tray

import (
	"encoding/binary"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestNativeActions(t *testing.T) {
	s := State{Current: "example", Country: "JP", Locked: "JP", Regions: []string{"JP", "DE"}, TUN: true, Ready: true}
	var actions, checked []string
	for _, item := range items(s) {
		if item.action == "" {
			continue
		}
		if item.disabled {
			t.Fatalf("%v unexpectedly disabled", item)
		}
		actions = append(actions, item.action)
		if item.checked {
			checked = append(checked, item.action)
		}
	}
	if !slices.Equal(actions, []string{"open", "web", "region:", "region:JP", "region:DE", "next", "system", "tun", "quit"}) || !slices.Equal(checked, []string{"region:JP", "tun"}) {
		t.Fatalf("actions %v checks %v", actions, checked)
	}
	for _, item := range items(State{}) {
		switch item.action {
		case "next", "system", "tun":
			if !item.disabled {
				t.Fatalf("%v available before setup", item)
			}
		case "region:":
			if !item.checked {
				t.Fatal("auto mode not checked")
			}
		}
	}
}

func TestTooltipFitsExplorer(t *testing.T) {
	for _, node := range []string{"✨" + strings.Repeat("🚀", 160), "a" + strings.Repeat("🐳", 160)} {
		tip := tooltip(State{Current: node, Country: "US", Status: "正常"})
		str := strings.TrimRight(string(utf16.Decode(tip[:])), "\x00")
		if tip[127] != 0 || strings.Contains(str, "�") || !strings.HasPrefix(str, "当前锁定: [US] ") || !strings.HasSuffix(str, "… | 状态: 正常") {
			t.Fatalf("invalid tooltip: %q", str)
		}
	}
}

func TestIconDirectory(t *testing.T) {
	icon := IconICO()
	if icon[2] != 1 || icon[4] != 5 {
		t.Fatal("missing ICO directory")
	}
	offset := 6 + 16*int(icon[4])
	for i := range int(icon[4]) {
		row := icon[6+16*i:]
		if int(binary.LittleEndian.Uint32(row[12:])) != offset || icon[offset] != 40 {
			t.Fatal("invalid DIB offset")
		}
		offset += int(binary.LittleEndian.Uint32(row[8:]))
	}
	if offset != len(icon) {
		t.Fatal("unexpected icon size")
	}
}
