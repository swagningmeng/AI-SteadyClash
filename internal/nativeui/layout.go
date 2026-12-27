//go:build windows

package nativeui

import (
	"math"
	"slices"
	"strconv"
	"strings"

	"aisteadyclash/internal/desktop"
)

// Coordinates are in logical pixels. The same rectangles drive painting and
// hit testing so display scaling never changes the meaning of a click.
const (
	pageSize = 16
	ink      = 0x0A0A0B
	slate    = 0x62646C
	icy      = 0xECECEC
	edge     = 0xE2E3E5
	paper    = 0xFFFFFF
	blue     = 0x007AFF
	teal     = blue
	tint     = 0xD1E4F8
	ember    = 0xED3438
	surface  = 0xF6F6F6
)

type panel struct {
	*canvas
	scene
}

func number(i int) string { return strconv.Itoa(i) }

func regionName(code string) string {
	switch code {
	case "US":
		return "美国"
	case "JP":
		return "日本"
	case "SG":
		return "新加坡"
	case "TW":
		return "台湾"
	case "CA":
		return "加拿大"
	case "GB":
		return "英国"
	case "AU":
		return "澳大利亚"
	case "DE":
		return "德国"
	case "KR":
		return "韩国"
	case "FR":
		return "法国"
	case "HK":
		return "香港"
	case "MO":
		return "澳门"
	case "CN":
		return "中国"
	case "RU":
		return "俄罗斯"
	default:
		return ""
	}
}

func regionLabel(code string) string {
	if code == "" {
		return "自动"
	}
	if name := regionName(code); name != "" {
		return name + "  " + code
	}
	return code
}

func phaseLabel(s desktop.State) string {
	switch s.Phase {
	case "starting":
		return "启动中"
	case "screening":
		return "筛选中"
	case "recovering":
		return "恢复中"
	case "switching":
		return "切换中"
	case "verifying":
		return "复核中"
	case "locked":
		return "已锁定"
	case "heartbeat":
		return "心跳检测"
	case "blocked":
		return "已阻断"
	}
	if !s.Configured {
		return "待配置"
	}
	return "已停止"
}

func (p panel) card(x, y, w, h int) {
	p.box(x, y, w, h, 7, paper)
}

func (p panel) field(x, y, w int, key string) {
	p.box(x, y, w, 40, 8, 0xC6D5DD)
	p.box(x+1, y+1, w-2, 38, 7, paper)
	p.edit(x+7, y+1, w-14, 38, key)
}

func (p panel) button(x, y, w, h int, key, label string, bg, fg int, enabled bool) {
	if enabled {
		p.hit(x, y, w, h, key)
		if p.Hover == key {
			switch bg {
			case teal:
				bg = 0x0060CC
			default:
				bg, fg = tint, teal
			}
		}
	} else {
		bg, fg = 0xEDF2F5, 0x8395A4
	}
	p.box(x, y, w, h, 5, bg)
	p.center(x+2, y, w-4, h, 14, false, fg, label)
}

func (p panel) toggle(x, y int, key string, active, enabled bool) {
	bg, knob := 0xACBECA, 0
	if active {
		bg, knob = teal, 20
	}
	if enabled {
		p.hit(x-6, y-6, 56, 36, key)
		if p.Hover == key {
			p.box(x-4, y-4, 52, 32, 16, tint)
		}
	} else if !active {
		bg = edge
	}
	p.box(x, y, 44, 24, 12, bg)
	p.box(x+3+knob, y+3, 18, 18, 9, paper)
}

func (p panel) pulse(x, y, scale, color int) {
	points := [][2]int{{0, 10}, {6, 10}, {9, 3}, {13, 17}, {16, 10}, {22, 10}}
	for i := 1; i < len(points); i++ {
		a, b := points[i-1], points[i]
		p.line(x+a[0]*scale, y+a[1]*scale, x+b[0]*scale, y+b[1]*scale, 2, color)
	}
}

// Navigation glyphs are drawn in logical pixels without an icon font.
func (p panel) glyph(id, x, y, bg int) {
	box := func(dx, dy, w, h, r, col int) { p.box(x+dx, y+dy, w, h, r, col) }
	line := func(x1, y1, x2, y2, t int) { p.line(x+x1, y+y1, x+x2, y+y2, t, ink) }
	switch id {
	case 0:
		line(1, 9, 10, 1, 3)
		line(10, 1, 19, 9, 3)
		box(4, 7, 12, 11, 1, ink)
		box(8, 12, 4, 7, 0, bg)
	case 1:
		for _, r := range []int{13, 8} {
			for i := -4; i < 4; i++ {
				pt := func(i int) (int, int) {
					a := float64(i) * .205
					return 10 + int(math.Round(float64(r)*math.Sin(a))), 17 - int(math.Round(float64(r)*math.Cos(a)))
				}
				a, b := pt(i)
				d, e := pt(i + 1)
				line(a, b, d, e, 3)
			}
		}
		box(8, 14, 5, 5, 3, ink)
	case 2:
		for _, j := range []int{1, 11} {
			box(1, j, 18, 8, 2, ink)
			box(3, j+2, 4, 4, 2, bg)
		}
	case 3:
		for i := 0; i < 4; i++ {
			a := float64(i) * math.Pi / 4
			dx, dy := int(math.Round(math.Sin(a)*9)), int(math.Round(math.Cos(a)*9))
			line(10-dx, 10-dy, 10+dx, 10+dy, 4)
		}
		box(2, 2, 16, 16, 8, ink)
		box(7, 7, 6, 6, 3, bg)
	case 4:
		box(0, 0, 20, 20, 10, ink)
		box(2, 2, 16, 16, 8, bg)
		box(5, 0, 10, 20, 6, ink)
		box(7, 2, 6, 16, 4, bg)
		line(2, 7, 18, 7, 2)
		line(2, 13, 18, 13, 2)
	case 5:
		line(7, 19, 7, 2, 3)
		line(3, 5, 7, 1, 2)
		line(7, 1, 11, 5, 2)
		line(7, 14, 12, 9, 2)
		line(12, 9, 17, 9, 2)
		line(14, 6, 17, 9, 2)
		line(17, 9, 14, 12, 2)
	case 6:
		for i := 0; i < 4; i++ {
			box(2, 3+i*4, 16-i/3*6, 2, 0, ink)
		}
	case 7:
		box(5, 0, 10, 15, 5, ink)
		box(7, 2, 6, 11, 3, bg)
		box(3, 5, 6, 4, 0, bg)
		box(2, 7, 16, 13, 2, ink)
		box(4, 9, 12, 9, 1, bg)
		box(8, 12, 4, 4, 2, ink)
	}
}

func (p panel) sidebar() {
	p.box(0, 0, 200, 700, 0, surface)
	p.box(199, 0, 1, 700, 0, edge)
	p.box(13, 21, 27, 27, 8, ink)
	p.pulse(15, 24, 1, paper)
	p.text(46, 15, 115, 39, 14, true, ink, "AI-SteadyClash")
	p.box(162, 24, 27, 21, 5, blue)
	p.center(162, 24, 27, 21, 12, true, paper, "AI")
	labels := [...]string{"首 页", "代 理", "订 阅", "设 置", "连 接", "规 则", "日 志", "测 试"}
	for i, id := range []int{0, 1, 2, 4, 5, 6, 7, 3} {
		y := 76 + 56*i
		key := "page:" + number(id)
		p.hit(10, y, 179, 48, key)
		bg := surface
		if p.Page == id {
			bg = tint
		} else if key == p.Hover {
			bg = 0xE8E8EC
		}
		p.box(10, y, 179, 48, 8, bg)
		p.glyph(id, 26, y+14, bg)
		p.center(60, y, 106, 48, 17, false, ink, labels[id])
	}
	p.meters()
}

func (p panel) meters() {
	p.box(20, 550, 159, 1, 0, 0xDADADB)
	p.box(20, 601, 159, 1, 0, edge)
	var peak int64 = 1
	data := p.Traffic
	if len(data) > 80 {
		data = data[len(data)-80:]
	}
	for _, s := range data {
		peak = max(peak, s.Up, s.Down)
	}
	const orange = 0xFF966B
	for i, s := range data {
		if i == 0 {
			continue
		}
		a := data[i-1]
		coord := func(n int64) int { return 601 - int(30*float64(max(0, n))/float64(peak)) }
		x := 20 + 158*(i-1)/(len(data)-1)
		x2 := 20 + 158*i/(len(data)-1)
		p.line(x, coord(a.Up), x2, coord(s.Up), 2, 0xFFB294)
		p.line(x, coord(a.Down), x2, coord(s.Down), 2, blue)
	}
	draw := func(y int, label, val, unit string, col int) {
		p.center(17, y, 23, 25, 16, false, slate, label)
		p.center(43, y, 109, 25, 15, false, col, val)
		p.center(148, y, 40, 25, 12, false, 0x828690, unit)
	}
	rate := func(y int, label string, n int64, col int) {
		v := float64(n)
		scale := 0
		for v >= 1024 && scale < 3 {
			scale++
			v /= 1024
		}
		digits := 0
		if scale > 0 && v < 100 {
			digits = 1
		}
		val := strconv.FormatFloat(v, 'f', digits, 64)
		if len(data) == 0 {
			val = "—"
		}
		draw(y, label, val, []string{"B/s", "KB/s", "MB/s", "GB/s"}[scale], col)
	}
	var sample desktop.Sample
	if len(data) > 0 {
		sample = data[len(data)-1]
	}
	rate(607, "↑", sample.Up, orange)
	rate(637, "↓", sample.Down, blue)
	memory := "—"
	if p.WorkingSet != 0 {
		memory = strconv.FormatFloat(float64(p.WorkingSet)/(1<<20), 'f', 1, 64)
	}
	draw(667, "", memory, "MB", ink)
	p.box(22, 674, 12, 12, 2, ink)
	p.box(24, 676, 8, 8, 1, surface)
	p.box(26, 678, 4, 4, 0, ink)
}

func draw(c *canvas, v scene) {
	p := panel{c, v}
	s := v.State
	c.box(0, 0, 1000, 700, 0, icy)
	c.box(200, 0, 800, 62, 0, surface)
	c.box(200, 62, 800, 1, 0, edge)
	p.sidebar()
	titles := [...]string{"首页", "代理组", "订阅", "设置", "连接", "规则", "日志", "测试"}
	c.text(220, 10, 167, 44, 21, true, ink, titles[v.Page])
	switch v.Page {
	case 0:
		p.overview()
	case 1:
		p.nodes()
	case 2:
		p.subscription()
	case 3:
		p.settings()
	default:
		p.details()
	}
	label, fg, bg := v.Notice, 0x0455AE, tint
	if label == "" {
		label, fg, bg = s.Error, ember, 0xFFF1E9
	}
	if label == "" {
		label, fg, bg = "关闭窗口后，客户端仍在系统托盘运行。", slate, surface
		if v.Page == 1 {
			label = "点击节点将重新验证真实地区和双探针。耗时单位为毫秒。"
		}
		if s.Busy {
			label = "正在处理，请稍候…"
		}
	}
	c.box(200, 660, 800, 40, 0, bg)
	c.text(218, 660, 764, 40, 13, false, fg, label)
}

func (p panel) overview() {
	s := p.State
	p.text(470, 13, 220, 36, 14, false, slate, "本机代理   127.0.0.1:"+number(s.MixedPort))
	p.button(689, 14, 139, 35, "web", "网页控制台", paper, blue, true)
	p.button(848, 14, 124, 35, "refresh", "更新订阅", paper, teal, s.Configured && !s.Busy)
	p.card(228, 80, 438, 233)
	// A decorative pulse, independent of the measured values below.
	for x := 526; x < 653; x += 14 {
		for y := 99; y < 175; y += 14 {
			p.box(x, y, 2, 2, 1, 0xD5E6F9)
		}
	}
	p.pulse(530, 84, 5, blue)
	p.box(635, 129, 10, 10, 5, blue)
	p.text(252, 98, 92, 28, 15, true, ink, "AI 出口")
	p.box(331, 99, 77, 26, 6, tint)
	p.center(331, 99, 77, 26, 13, true, blue, phaseLabel(s))
	region, node := "正在验证出口", "选定节点前暂停转发 AI 流量"
	switch {
	case !s.Configured:
		region, node = "添加订阅", "导入本地 YAML 或 HTTPS 链接，自动验证可用地区。"
	case !s.Running:
		region, node = "内核未启动", "请更新订阅或检查代理端口。"
	case s.Current != "":
		region, node = regionLabel(s.Country), s.Current
	case s.Phase == "blocked":
		region, node = "暂无合格节点", "可重新检测，或调整地区策略。"
	}
	p.text(251, 136, 275, 44, 27, true, ink, region)
	p.text(252, 181, 390, 30, 15, false, slate, node)
	if !s.Configured {
		p.button(252, 241, 152, 43, "page:2", "导入订阅    →", blue, paper, true)
	} else {
		p.button(252, 241, 152, 43, "next", "换同区下一条", blue, paper, !s.Busy && s.Current != "")
		p.button(417, 241, 113, 43, "retry", "重新检测", icy, blue, s.Running && !s.Busy)
	}
	p.card(682, 80, 290, 233)
	p.text(704, 96, 230, 34, 17, true, ink, "流量接管")
	p.text(704, 145, 170, 24, 16, true, ink, "系统代理")
	p.text(704, 172, 190, 23, 13, false, slate, "遵循 Windows 代理的应用")
	p.toggle(905, 155, "system", s.System, !s.Busy && (s.Running || s.System))
	p.box(704, 211, 245, 1, 0, edge)
	p.text(704, 226, 170, 25, 16, true, ink, "安全 TUN")
	p.text(704, 254, 198, 23, 13, false, slate, "回环直连，需管理员权限")
	p.toggle(905, 236, "tun", s.TUN, !s.Busy && (s.Running || s.TUN))
	p.card(228, 329, 744, 113)
	p.text(250, 344, 106, 29, 16, true, ink, "锁定地区")
	desc := "自动模式按从左到右的顺序优选"
	if s.Locked != "" {
		desc = "仅限 " + regionLabel(s.Locked) + "，故障时只换同地区节点"
	}
	p.text(355, 344, 449, 29, 13, false, slate, desc)
	p.button(840, 343, 110, 31, "page:3", "调整优先级", icy, teal, true)
	width := min(5, len(s.Regions))
	quick := append([]string{""}, s.Regions[:width]...)
	for i, r := range quick {
		bg, fg := icy, slate
		if r == s.Locked {
			bg, fg = teal, paper
		}
		p.button(250+118*i, 387, 108, 36, "region:"+r, regionLabel(r), bg, fg, s.Running && !s.Busy)
	}
	p.card(228, 458, 744, 131)
	p.text(250, 471, 130, 29, 16, true, ink, "连接状态")
	p.button(840, 470, 110, 31, "page:1", "查看节点", icy, teal, true)
	count, latency := 0, "—"
	for _, n := range s.Candidates {
		if passed(n) {
			count++
		}
		if n.Name == s.Current && n.CheckedAt != "" {
			latency = strconv.FormatInt(n.LatencyMS, 10) + " ms"
		}
	}
	activity := "等待锁定"
	if s.Active {
		activity = "活跃"
	} else if s.Current != "" {
		activity = "空闲"
	}
	values := []string{activity, latency, number(count) + " / " + number(len(s.Candidates)), shortTime(s.ChangedAt)}
	if s.Current == "" {
		values[3] = "—"
	}
	for i, label := range []string{"AI 会话", "当前探测耗时", "双探针通过 / 总数", "锁定时间"} {
		x := 250 + 181*i
		if i > 0 {
			p.box(x-19, 515, 1, 50, 0, edge)
		}
		p.text(x, 509, 153, 23, 13, false, slate, label)
		p.text(x, 534, 153, 34, 19, true, ink, values[i])
	}
}

func passed(n desktop.Candidate) bool { return n.Trace && n.OpenAI && n.Google && n.Reason == "" }

func regionOK(s desktop.State, code string) bool {
	return code != "" && slices.Contains(s.Regions, code) && (s.Locked == "" || s.Locked == code)
}
func filtered(s desktop.State, filter string, scope int) []desktop.Candidate {
	q := strings.ToLower(strings.TrimSpace(filter))
	if q == "" && scope == 0 {
		return s.Candidates
	}
	target := s.Locked
	if target == "" {
		target = s.Country
	}
	var out []desktop.Candidate
	for _, n := range s.Candidates {
		if scope == 1 && !(passed(n) && regionOK(s, n.Country) && n.CooldownUntil == "") {
			continue
		}
		if scope == 2 && (target == "" || n.Country != target) {
			continue
		}
		if q == "" || strings.Contains(strings.ToLower(n.Name+" "+n.Country+" "+regionName(n.Country)+" "+n.Protocol), q) {
			out = append(out, n)
		}
	}
	return out
}

func (p panel) flag(x, y int, code string) {
	const red = 0xE8212C
	switch code {
	case "JP":
		p.box(x, y, 17, 12, 2, 0xEEEEEE)
		p.box(x+5, y+3, 7, 7, 4, red)
	case "US":
		p.box(x, y, 17, 12, 2, paper)
		for j := 0; j < 6; j++ {
			p.box(x, y+j*2, 17, 1, 0, red)
		}
		p.box(x, y, 8, 7, 0, 0x234583)
		for j := 0; j < 3; j++ {
			p.box(x+1+j*2, y+2, 1, 1, 0, paper)
			p.box(x+1+j*2, y+4, 1, 1, 0, paper)
		}
	case "TW":
		p.box(x, y, 17, 12, 2, red)
		p.box(x, y, 9, 7, 0, 0x214392)
		p.box(x+3, y+2, 3, 3, 2, paper)
	case "SG":
		p.box(x, y, 17, 12, 2, edge)
		p.box(x, y, 17, 6, 1, red)
		p.box(x+1, y+6, 15, 5, 0, paper)
		p.box(x+2, y+1, 4, 4, 2, paper)
		p.box(x+3, y+1, 4, 4, 2, red)
		p.box(x+7, y+2, 2, 2, 1, paper)
	case "HK":
		p.box(x, y, 17, 12, 2, 0xEC2310)
		for _, a := range [][2]int{{8, 2}, {11, 4}, {10, 8}, {6, 8}, {5, 4}} {
			p.box(x+a[0], y+a[1], 2, 2, 1, paper)
		}
	default:
		if code == "" {
			code = "?"
		}
		p.center(x-2, y-4, 21, 20, 11, true, slate, code)
	}
}

func (p panel) proxyCard(x, y int, n desktop.Candidate) {
	s := p.State
	key := "pick:" + n.Name
	current := n.Name == s.Current
	allowed := n.Country == "" || regionOK(s, n.Country)
	cooled := n.CooldownUntil != ""
	bg := paper
	if s.Running && !s.Busy && allowed && !cooled {
		p.hit(x, y, 380, 56, key)
		if p.Hover == key {
			bg = 0xE6F2FF
		}
	}
	if current {
		bg = 0xC9DCF0
		p.box(x-3, y, 377, 56, 6, blue)
	}
	p.box(x, y, 380, 56, 6, bg)
	p.flag(x+12, y+11, n.Country)
	p.text(x+34, y+4, 252, 25, 14, false, ink, n.Name)
	left := x + 12
	chip := func(label string, width int) {
		p.box(left, y+32, width, 17, 3, 0xC6C8CC)
		p.box(left+1, y+33, width-2, 15, 2, bg)
		p.center(left, y+32, width, 17, 11, false, 0x696C71, label)
		left += width + 5
	}
	if n.Protocol != "" {
		chip(n.Protocol, 15+7*len(n.Protocol))
	}
	if n.UDP {
		chip("UDP", 31)
	}
	if n.Country != "" {
		chip(n.Country, 28)
	}
	switch {
	case current:
		p.text(left+4, y+30, 86, 21, 12, false, 0x0059BC, "已锁定")
	case cooled:
		p.text(left+4, y+30, 118, 21, 12, false, 0x9B6200, "冷却至 "+shortTime(n.CooldownUntil))
	case !allowed:
		p.text(left+4, y+30, 86, 21, 12, false, slate, "地区不符")
	}
	label, col := "未测", 0x8C9096
	if n.CheckedAt != "" {
		switch {
		case !passed(n):
			label, col = "失败", ember
			switch {
			case strings.Contains(n.Reason, "超时"):
				label = "timeout"
			case n.OpenAI && !n.Google:
				label = "Google"
			case n.Trace && !n.OpenAI:
				label = "OpenAI"
			case !n.Trace:
				label = "出口失败"
			}
		default:
			label, col = strconv.FormatInt(n.LatencyMS, 10), 0x009341
			if n.LatencyMS >= 500 {
				col = 0xDE7F00
			} else if n.LatencyMS >= 250 {
				col = blue
			}
		}
	}
	w := len(label)*8 + 8
	if label == "未测" || label == "失败" {
		w = 36
	}
	p.center(x+370-w, y, w, 56, 14, false, col, label)
}

func (p panel) nodes() {
	s := p.State
	list := filtered(s, p.Filter, p.Scope)
	p.text(374, 11, 126, 40, 14, false, slate, "搜索节点或地区")
	p.field(493, 11, 268, "filter")
	x := 781
	for i, label := range []string{"全部", "合规", "当前地区"} {
		w := 58
		if i == 2 {
			w = 86
		}
		key := "scope:" + number(i)
		p.hit(x, 16, w, 32, key)
		bg, fg := surface, blue
		if i == p.Scope {
			bg, fg = blue, paper
		} else if key == p.Hover {
			bg = tint
		}
		p.box(x, 16, w+1, 32, 2, 0x84B8FF)
		p.box(x+1, 17, w-1, 30, 1, bg)
		p.center(x, 16, w, 32, 14, false, fg, label)
		x += w
	}
	start := max(0, min(p.Offset, max(0, (len(list)-1)/pageSize*pageSize)))
	for i, n := range list[start:min(start+pageSize, len(list))] {
		p.proxyCard(216+(i%2)*388, 76+(i/2)*64, n)
	}
	if len(list) == 0 {
		msg := "没有符合筛选条件的节点"
		if len(s.Candidates) == 0 {
			msg = "导入订阅后，在这里查看节点的体检结果。"
		}
		p.center(216, 270, 768, 40, 16, false, slate, msg)
		if !s.Configured {
			p.button(536, 334, 128, 37, "page:2", "导入订阅", blue, paper, true)
		}
	}
	p.text(218, 603, 272, 37, 14, false, slate, "共 "+number(len(list))+" 个节点     第 "+number(start/pageSize+1)+" / "+number(max(1, (len(list)+pageSize-1)/pageSize))+" 页")
	p.button(651, 604, 123, 35, "retry", "重新检测", paper, blue, s.Running && !s.Busy)
	p.button(794, 604, 90, 35, "prev", "上一页", paper, ink, start > 0)
	p.button(894, 604, 90, 35, "more", "下一页", paper, ink, start+pageSize < len(list))
}

func (p panel) subscription() {
	s := p.State
	p.button(812, 13, 160, 36, "refresh", "更新已保存的订阅", paper, teal, s.Configured && !s.Busy)
	p.card(228, 80, 744, 219)
	p.text(252, 98, 222, 35, 18, true, ink, "订阅来源")
	label := "未配置"
	if s.Configured {
		label = "本地 YAML 文件"
		if s.SourceKind == "https" {
			label = "HTTPS 订阅"
		}
	}
	p.box(801, 102, 145, 29, 8, tint)
	p.center(801, 102, 145, 29, 13, true, teal, label)
	msg := "输入 HTTPS 订阅地址，或选择本机 YAML 文件。"
	if s.Configured {
		msg = "留空继续使用已保存的订阅。填写新地址或文件路径可替换订阅。"
	}
	p.text(252, 142, 670, 28, 14, false, slate, msg)
	p.field(252, 182, 569, "source")
	p.button(834, 182, 113, 40, "browse", "选择文件", icy, teal, !s.Busy)
	p.text(252, 239, 680, 29, 14, false, slate, "支持带有 proxies 列表的 Clash YAML，文件不超过 4 MiB，最多 2,048 个节点。")
	p.card(228, 315, 744, 194)
	p.text(252, 335, 304, 30, 16, true, ink, "自动更新间隔（小时）")
	p.text(612, 335, 304, 30, 16, true, ink, "本机混合端口")
	p.field(252, 379, 327, "hours")
	p.field(612, 379, 335, "port")
	p.text(252, 436, 327, 28, 14, false, slate, "填 0 关闭自动更新，最多 168 小时。")
	p.text(612, 436, 332, 28, 14, false, slate, "修改前请先关闭系统代理与 TUN。")
	p.text(230, 537, 547, 42, 14, false, slate, "订阅地址由当前 Windows 用户加密保存。")
	p.button(818, 536, 154, 42, "save", "保存并应用", teal, paper, !s.Busy)
}

func (p panel) settings() {
	s := p.State
	p.card(228, 80, 744, 184)
	p.text(252, 96, 415, 32, 16, true, ink, "允许地区与优先级")
	p.text(739, 96, 200, 32, 16, true, ink, "锁定地区")
	p.field(252, 140, 463, "regions")
	p.field(739, 140, 208, "locked")
	p.text(252, 193, 463, 26, 14, false, slate, "地区码用逗号分隔，越靠前优先级越高。")
	p.text(252, 219, 463, 26, 14, false, slate, "禁用 HK、MO、CN、RU。")
	p.text(739, 193, 208, 26, 14, false, slate, "填单个地区码，留空自动。")
	p.card(228, 280, 744, 144)
	p.text(252, 293, 530, 30, 16, true, ink, "追加 AI 进程")
	p.field(252, 333, 695, "processes")
	p.text(252, 382, 695, 27, 14, false, slate, "已包含 Antigravity.exe。其他 .exe 文件名用逗号分隔，最多 64 个。")
	p.card(228, 440, 744, 78)
	p.text(252, 449, 440, 28, 16, true, ink, "日常分流组自动测速")
	p.text(252, 478, 576, 26, 14, false, slate, "仅用于普通网页与视频，AI 会话始终由调度器独立锁定。")
	p.toggle(900, 467, "daily", p.Daily, !s.Busy)
	if !s.Configured {
		p.text(230, 537, 515, 42, 14, false, slate, "首次保存请先前往「订阅」添加来源。")
	}
	p.button(818, 536, 154, 42, "save", "保存并应用", teal, paper, !s.Busy && s.Configured)
	p.button(822, 13, 150, 36, "web", "打开网页控制台", paper, blue, true)
}
