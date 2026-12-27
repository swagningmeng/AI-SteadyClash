package nativeui

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unsafe"

	"aisteadyclash/internal/desktop"
	"golang.org/x/sys/windows"
)

type snapshot struct {
	details desktop.Details
	memory  uint64
}

var processMemory = windows.NewLazySystemDLL("kernel32.dll").NewProc("K32GetProcessMemoryInfo")

func memoryBytes() uint64 {
	var counters struct {
		Size, Faults  uint32
		Peak, Current uintptr
		Quotas        [6]uintptr
	}
	counters.Size = uint32(unsafe.Sizeof(counters))
	ok, _, _ := processMemory.Call(uintptr(windows.CurrentProcess()), uintptr(unsafe.Pointer(&counters)), uintptr(counters.Size))
	if ok == 0 {
		return 0
	}
	return uint64(counters.Current)
}

// The monitor is owned by the window and stops entirely on close. No
// throughput request ever leaves the machine or triggers a business probe.
func (w *window) sample(ctx context.Context) {
	c, ok := w.Control.(interface {
		Details(context.Context) desktop.Details
	})
	if !ok {
		return
	}
	for ctx.Err() == nil {
		if w.minimized.Load() {
			select {
			case <-ctx.Done():
				return
			case <-w.resumed:
				continue
			}
		}
		deadline, cancel := context.WithTimeout(ctx, 900*time.Millisecond)
		d := c.Details(deadline)
		cancel()
		if ctx.Err() != nil {
			return
		}
		select {
		case w.stats <- snapshot{d, memoryBytes()}:
			if active.Load() == w {
				postMessage.Call(w.hwnd, detailed, 0, 0)
			}
		default:
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (w *window) limits() (n, step int) {
	switch w.v.Page {
	case 1:
		return len(filtered(w.v.State, w.v.Filter, w.v.Scope)), pageSize
	case 4:
		return len(w.v.Flows), 11
	case 6:
		return len(w.v.Logs), 11
	case 7:
		return len(w.v.State.Candidates), 11
	}
	return 0, 1
}
func (w *window) fixOffset() {
	n, step := w.limits()
	if w.v.Offset >= n {
		w.v.Offset = max(0, (n-1)/step*step)
	}
}
func volume(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}
func (p panel) details() {
	st := p.State
	if p.Page == 5 {
		p.rules()
		return
	}
	type column struct {
		x, width int
		label    string
	}
	count := 0
	var columns []column
	var subtitle, empty string
	switch p.Page {
	case 4:
		count = len(p.Flows)
		subtitle = "每秒读取一次本机内核快照，按连接统计累计流量。"
		empty = "当前没有活动连接"
		columns = []column{{234, 237, "目标或进程"}, {477, 251, "节点与策略组"}, {747, 92, "上传"}, {853, 100, "下载"}}
	case 6:
		count = len(p.Logs)
		subtitle = "仅在内存中保留最近 80 条客户端事件。"
		empty = "本次运行还没有事件"
		columns = []column{{234, 95, "时间"}, {336, 612, "事件"}}
	case 7:
		count = len(st.Candidates)
		subtitle = "核验当前节点，失败时查找合规替补。"
		empty = "导入订阅后显示双探针检测结果"
		columns = []column{{234, 189, "节点"}, {430, 62, "出口"}, {502, 80, "OpenAI"}, {586, 80, "Google"}, {675, 78, "耗时"}, {758, 126, "诊断"}, {887, 86, "检测时间"}}
		p.button(852, 15, 126, 34, "retry", "重新检测", teal, paper, st.Running && !st.Busy)
	}
	p.text(365, 12, 475, 39, 14, false, slate, subtitle)
	p.card(216, 76, 768, 514)
	for _, col := range columns {
		p.text(col.x, 76, col.width, 44, 14, true, slate, col.label)
	}
	p.box(230, 120, 736, 1, 0, edge)
	if count == 0 {
		p.center(233, 229, 735, 180, 16, false, slate, empty)
	}
	start := max(0, min(p.Offset, (count-1)/11*11))
	for i := start; i < min(count, start+11); i++ {
		y := 121 + (i-start)*42
		cell := func(j int, s string, color int) { c := columns[j]; p.text(c.x, y, c.width, 42, 14, false, color, s) }
		if i != start {
			p.box(232, y, 736, 1, 0, edge)
		}
		switch p.Page {
		case 4:
			f := p.Flows[i]
			color := ink
			if f.AI {
				color = teal
			}
			cell(0, f.Name, ink)
			cell(1, f.Route, color)
			cell(2, volume(f.Up), ink)
			cell(3, volume(f.Down), ink)
		case 6:
			at, what, _ := strings.Cut(p.Logs[i], "  ")
			cell(0, at, slate)
			cell(1, what, ink)
		case 7:
			n := st.Candidates[i]
			cell(0, n.Name, ink)
			cc := n.Country
			if cc == "" {
				cc = "—"
			}
			cell(1, cc, ink)
			mark := func(j int, attempt, passed bool) {
				switch {
				case passed:
					cell(j, "通过", 0x008b51)
				case attempt:
					cell(j, "失败", ember)
				default:
					cell(j, "—", slate)
				}
			}
			mark(2, n.Trace, n.OpenAI)
			mark(3, n.OpenAI, n.Google)
			if n.CheckedAt != "" {
				cell(4, fmt.Sprintf("%d ms", n.LatencyMS), ink)
			}
			label, color := n.Reason, ember
			if label == "" {
				label, color = "等待检测", slate
				if n.Google && n.OpenAI && n.Trace {
					label, color = "双探针通过", 0x008b51
				}
				if n.CooldownUntil != "" {
					label, color = "冷却至 "+shortTime(n.CooldownUntil), slate
				}
			}
			cell(5, label, color)
			cell(6, shortTime(n.CheckedAt), slate)
		}
	}
	p.text(222, 600, 312, 40, 14, false, slate, fmt.Sprintf("共 %d 条    第 %d / %d 页", count, start/11+1, max(1, (count+10)/11)))
	p.button(782, 604, 94, 34, "prev", "上一页", paper, teal, start > 0)
	p.button(885, 604, 94, 34, "more", "下一页", paper, teal, start+11 < count)
}
func expired(iso string) bool {
	t, err := time.Parse(time.RFC3339, iso)
	return err == nil && !time.Now().Before(t)
}
func shortTime(iso string) string {
	if t, e := time.Parse(time.RFC3339, iso); e == nil {
		return t.Local().Format("15:04:05")
	}
	return "—"
}
func (p panel) rules() {
	p.text(367, 11, 470, 42, 14, false, slate, "按顺序匹配，使用本地生成的规则。")
	p.button(851, 15, 126, 34, "page:3", "管理进程", teal, paper, true)
	procs := "Antigravity.exe"
	if len(p.State.Processes) > 0 {
		procs += "、" + strings.Join(p.State.Processes, "、")
	}
	rows := [][3]string{
		{"本机回环", "127.0.0.0/8、::1/128、localhost 及其子域名", "DIRECT"},
		{"禁用指定域名 QUIC", "UDP 443 · ChatGPT、OpenAI、oaistatic、Google、googleapis、gstatic", "REJECT"},
		{"AI 进程", procs, "AI-稳流锁区组"},
		{"AI 相关域名", "OpenAI、ChatGPT、Claude、Gemini、googleapis.com、Antigravity 等", "AI-稳流锁区组"},
		{"其他连接", "其余未命中的连接", "日常通用分流组"},
	}
	for i, r := range rows {
		y := 76 + i*102
		p.card(216, y, 768, 92)
		p.text(237, y+10, 445, 32, 16, true, ink, fmt.Sprintf("%02d     %s", i+1, r[0]))
		p.text(237, y+43, 724, 33, 14, false, slate, r[1])
		p.center(813, y+12, 152, 29, 14, true, teal, r[2])
	}
	p.text(220, 594, 750, 48, 14, false, slate, "规则仅适用于进入内核的流量。锁区组未通过检测时会阻断新的 AI 连接。")
}
