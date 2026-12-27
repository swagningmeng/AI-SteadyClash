package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"aisteadyclash/internal/engine"
	"aisteadyclash/internal/prober"
	"aisteadyclash/internal/scheduler"
)

var states = map[string]string{
	"starting": "正在启动", "screening": "筛选中", "locked": "已锁定",
	"heartbeat": "存活确认中", "switching": "同区换线中", "verifying": "故障复核中",
	"recovering": "恢复同区线路中", "blocked": "等待合格节点", "stopped": "已停止",
}

func nodeLabel(name string) string {
	// A subscription label can contain a URL or terminal control characters.
	lower := strings.ToLower(name)
	if strings.Contains(lower, "://") || strings.Contains(lower, "token=") ||
		strings.Contains(lower, "password=") || (strings.Contains(name, "@") && strings.Contains(name, ":")) {
		return "（已隐藏敏感名称）"
	}
	return strconv.QuoteToGraphic(name)
}

func showStatus(out io.Writer, st engine.Status, all bool) {
	state := states[st.State]
	if state == "" {
		state = "等待调度"
	}
	target := st.Policy.LockedRegion
	if target == "" {
		target = "自动"
	}
	fmt.Fprintf(out, "%s ｜ 允许顺序 %s ｜ 地区 %s\n", state, strings.Join(st.Policy.Regions, " > "), target)
	if st.Current == "" {
		fmt.Fprintln(out, "AI 连接已阻断，尚未选定通过验证的节点。")
	} else {
		activity := "空闲"
		if st.Active {
			activity = "有活跃连接"
		}
		fmt.Fprintf(out, "当前 [%s] %s ｜ %s\n", st.Country, nodeLabel(st.Current), activity)
	}
	if st.LastError != "" {
		detail := "上次操作未完成，请检查节点或重试"
		switch {
		case st.LastError == scheduler.ErrNoCandidate.Error():
			detail = "当前地区没有通过验证的候选节点"
		case strings.HasPrefix(st.LastError, "switched, cleanup failed"):
			detail = "已切换，部分旧连接未能清理"
		case st.LastError == prober.ErrRoute.Error():
			detail = "本机探测通道不可用"
		}
		fmt.Fprintln(out, detail)
	}
	if !all {
		return
	}
	fmt.Fprintf(out, "候选节点 %d 个，耗时为整次检测耗时。\n", len(st.Candidates))
	for _, r := range st.Candidates {
		fmt.Fprint(out, nodeLabel(r.Node.Name))
		if r.CheckedAt.IsZero() {
			fmt.Fprintln(out, " ｜ 尚未检测")
			continue
		}
		loc := r.Country
		if !prober.ValidCountry(loc) {
			loc = "--"
		}
		fmt.Fprintf(out, " ｜ loc=%s ｜ Trace %s ｜ OpenAI %s ｜ Google %s ｜ %d ms",
			loc, mark(true, r.TraceOK), mark(r.TraceOK, r.OpenAIOK), mark(r.OpenAIOK, r.GoogleOK), r.Latency.Milliseconds())
		if reason := probeFailure(r.Reason); reason != "" {
			fmt.Fprint(out, " ｜ ", reason)
		}
		if r.Country != "" && (!slices.Contains(st.Policy.Regions, r.Country) || st.Policy.LockedRegion != "" && r.Country != st.Policy.LockedRegion) {
			fmt.Fprint(out, " ｜ 地区不符")
		}
		if until, ok := st.Cooldowns[r.Node.Name]; ok && time.Now().Before(until) {
			fmt.Fprint(out, " ｜ 冷却至 ", until.Local().Format("15:04:05"))
		}
		if st.Current == r.Node.Name {
			fmt.Fprint(out, " ｜ 当前")
		}
		fmt.Fprintln(out)
	}
}

func mark(checked, ok bool) string {
	if ok {
		return "通过"
	}
	if !checked {
		return "未测"
	}
	return "失败"
}

// Result.Reason is diagnostic data. Only surface known categories, never
// relay arbitrary text from HTTP responses or the controller.
func probeFailure(reason string) string {
	switch {
	case reason == "":
		return ""
	case reason == "exit country changed":
		return "出口地区已改变"
	case strings.Contains(reason, prober.ErrDenied.Error()):
		return "被拦截或要求验证"
	case strings.Contains(reason, context.DeadlineExceeded.Error()):
		return "探测超时"
	case strings.Contains(reason, prober.ErrRoute.Error()):
		return "本机通道不可用"
	case strings.Contains(reason, "exit country"):
		return "无法确认出口地区"
	default:
		return "探测未通过"
	}
}
