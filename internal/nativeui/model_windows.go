// Package nativeui implements a native Win32 dashboard. It owns no network
// connection and needs no browser runtime. Closing it releases the UI thread.
package nativeui

import (
	"errors"
	"slices"
	"strconv"
	"strings"

	"aisteadyclash/internal/desktop"
)

type Controls = desktop.Controls

type scene struct {
	State      desktop.State
	Scope      int
	WorkingSet uint64
	desktop.Details
	Page, Offset  int
	Hover, Notice string
	Daily         bool
	Filter        string
}
type area struct {
	x, y, w, h int
	key        string
}
type layout struct{ hits, edits []area }

func (c *canvas) hit(x, y, w, h int, key string) { c.hits = append(c.hits, area{x, y, w, h, key}) }
func (c *canvas) edit(x, y, w, h int, key string) {
	c.box(x, y, w, h, 0, 0xffffff)
	c.edits = append(c.edits, area{x, y, w, h, key})
}
func (l *layout) at(x, y int) string {
	for _, a := range l.hits {
		if x >= a.x && x < a.x+a.w && y >= a.y && y < a.y+a.h {
			return a.key
		}
	}
	return ""
}
func fields(st desktop.State) map[string]string {
	return map[string]string{"source": "", "port": strconv.Itoa(st.MixedPort), "hours": strconv.Itoa(st.RefreshHours),
		"regions": strings.Join(st.Regions, ", "), "locked": st.Locked, "processes": strings.Join(st.Processes, ", ")}
}
func splitList(s string) []string {
	out := strings.FieldsFunc(s, func(ch rune) bool { return strings.ContainsRune(",，、;\r\n", ch) })
	for i := range out {
		out[i] = strings.TrimSpace(out[i])
	}
	return slices.DeleteFunc(out, func(s string) bool { return s == "" })
}

func action(cmd string, v scene, read func(string) string) (desktop.Action, error) {
	st := v.State
	a := desktop.Action{Kind: cmd}
	if r, ok := strings.CutPrefix(cmd, "region:"); ok {
		a.Kind = "region"
		a.Region = r
		return a, nil
	}
	if name, ok := strings.CutPrefix(cmd, "pick:"); ok {
		a.Kind = "pick"
		a.Node = name
		return a, nil
	}
	switch cmd {
	case "next", "refresh", "retry":
	case "system", "tun":
		value := (cmd == "tun" && !st.TUN) || (cmd == "system" && !st.System)
		a.Enabled = &value
	case "save":
		a.Regions, a.Locked, a.Processes = st.Regions, st.Locked, st.Processes
		a.RefreshHours, a.MixedPort, a.DailyAuto = st.RefreshHours, st.MixedPort, st.DailyAuto
		switch v.Page {
		case 2:
			a.Source = strings.TrimSpace(read("source"))
			hours, e := strconv.Atoi(strings.TrimSpace(read("hours")))
			if e != nil {
				return a, errors.New("请输入刷新间隔，填 0 关闭自动更新。")
			}
			port, e := strconv.Atoi(strings.TrimSpace(read("port")))
			if e != nil {
				return a, errors.New("请输入有效的混合代理端口。")
			}
			a.RefreshHours, a.MixedPort = hours, port
		case 3:
			a.Regions = splitList(read("regions"))
			a.Locked = strings.TrimSpace(read("locked"))
			if strings.EqualFold(a.Locked, "auto") || a.Locked == "自动" {
				a.Locked = ""
			}
			a.Processes = splitList(read("processes"))
			a.DailyAuto = v.Daily
		default:
			return a, errors.New("请先打开订阅或设置。")
		}
	default:
		return a, errors.New("不支持的操作。")
	}
	return a, nil
}
