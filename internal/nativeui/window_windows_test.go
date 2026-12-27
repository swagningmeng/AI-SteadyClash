package nativeui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"
	"unsafe"

	"aisteadyclash/internal/desktop"
)

type testControl struct{ state desktop.State }

func (t testControl) Snapshot() desktop.State                  { return t.state }
func (t testControl) Do(context.Context, desktop.Action) error { return nil }

func example() desktop.State {
	return desktop.State{Configured: true, Running: true, SourceKind: "https", MixedPort: 7890, Regions: []string{"US", "SG", "JP", "TW"}, Processes: []string{"agent.exe"},
		Phase: "locked", Country: "JP", Current: "本机测试 · A", Locked: "JP", ChangedAt: "2026-12-27T16:05:45Z",
		Candidates: []desktop.Candidate{
			{Name: "本机测试 · A", Country: "JP", LatencyMS: 2063, Trace: true, OpenAI: true, Google: true, CheckedAt: "2026-12-27T16:05:45Z"},
			{Name: "本机测试 · B", Country: "JP", LatencyMS: 1556, Trace: true, OpenAI: true, Google: true, CheckedAt: "2026-12-27T16:05:31Z", CooldownUntil: "2026-12-27T16:35:45Z"},
			{Name: "断线测试", LatencyMS: 3557, CheckedAt: "2026-12-27T16:05:33Z", Reason: "出口检测失败"},
		}}
}
func TestNativeLayouts(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	c, err := newCanvas(1)
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	st := example()
	st.Candidates[0].Protocol = "http"
	st.Candidates[1].Protocol = "http"
	st.Candidates[2].Protocol = "http"
	for i := range 9 {
		c.layout = layout{}
		if i == 8 {
			st = desktop.State{MixedPort: 7890, Regions: []string{"US", "SG", "JP", "TW"}}
		}
		v := scene{State: st, Page: i % 8}
		if i == 1 {
			v.State.Locked = ""
			v.State.Current = "日本 01 [A]"
			v.State.Candidates = nil
			for j, code := range []string{"US", "US", "US", "US", "SG", "SG", "SG", "SG", "JP", "JP", "JP", "JP", "TW", "TW", "TW", "TW", "JP"} {
				n := desktop.Candidate{Name: fmt.Sprintf("%s %02d", regionName(code), (j/2)%2+1), Protocol: "trojan", UDP: true, Country: code, CheckedAt: "2026-12-27T16:05:45Z", Trace: true, OpenAI: true, Google: true, LatencyMS: int64([]int{65, 73, 114, 360, 695, 665, 521, 614, 138, 56, 305, 237, 52, 163, 134, 78, 179}[j])}
				if j%2 == 1 {
					n.Name += " [A]"
					n.Protocol = "anytls"
				}
				if j == 6 {
					n.Country = ""
					n.Reason = "请求超时"
					n.Trace = false
					n.OpenAI = false
					n.Google = false
				}
				v.State.Candidates = append(v.State.Candidates, n)
			}
			for j := range 45 {
				v.Traffic = append(v.Traffic, desktop.Sample{Up: int64((j * j * 41) % 3750), Down: int64((j*43 + j*j*11) % 4328)})
			}
			v.WorkingSet = 12 << 20
			v.Notice = "示例数据    ·    点击节点会重新核验出口地区与双探针。"
		}
		draw(c, v)
		for pos, page := range []int{0, 1, 2, 4, 5, 6, 7, 3} {
			if c.at(40, 100+pos*56) != "page:"+strconv.Itoa(page) {
				t.Fatal("navigation mismatch", page)
			}
		}
		if i == 1 && c.at(264, 96) != "pick:美国 01" {
			t.Fatal("proxy card", c.hits)
		}
		for _, a := range append(c.hits, c.edits...) {
			if a.x < 0 || a.y < 0 || a.x+a.w > 1000 || a.y+a.h > 700 {
				t.Fatal("outside window", a)
			}
		}
		if dir := os.Getenv("AI_STEADY_RENDER_DIR"); dir != "" {
			f, err := os.Create(filepath.Join(dir, "desktop-"+strconv.Itoa(i)+".png"))
			if err != nil {
				t.Fatal(err)
			}
			values := fields(st)
			for _, a := range c.edits {
				c.text(a.x+9, a.y, a.w-18, a.h, 15, false, ink, values[a.key])
			}
			err = c.png(f)
			if e := f.Close(); err != nil || e != nil {
				t.Fatal(err, e)
			}
		}
	}
}

func TestHiddenWindowLifecycle(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) == 8 && (unsafe.Sizeof(openFile{}) != 152 || unsafe.Sizeof(paint{}) != 72 || unsafe.Sizeof(class{}) != 80 || unsafe.Sizeof(message{}) != 48) {
		t.Fatal("unexpected Win64 ABI")
	}
	for range 2 {
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		w := window{Host: &Host{Context: ctx, Control: testControl{example()}}}
		visited := false
		err := w.run(func(w *window) {
			visited = true
			w.invoke("page:1")
			w.set("filter", "日本")
			if len(filtered(w.v.State, w.v.Filter, w.v.Scope)) != 2 {
				t.Error("filter did not change")
			}
			w.invoke("page:2")
			w.set("source", "https://example.invalid/unused")
			w.set("port", "23118")
			a, err := action("save", w.v, w.read)
			if err != nil || a.Source == "" || a.MixedPort != 23118 || a.Locked != "JP" {
				t.Error("subscription form", err)
			}
			w.invoke("page:3")
			w.set("processes", "Agent2.exe, Extra.exe")
			w.set("regions", "JP, US")
			w.invoke("daily")
			a, err = action("save", w.v, w.read)
			if err != nil || len(a.Processes) != 2 || len(a.Regions) != 2 || !a.DailyAuto || a.Source != "" || a.MixedPort != 7890 {
				t.Error("settings form", err)
			}
			w.invoke("page:0")
			a, err = action("region:US", w.v, w.read)
			if err != nil || a.Region != "US" || a.Kind != "region" {
				t.Error("region buttons")
			}
			a, err = action("system", w.v, w.read)
			if err != nil || a.Enabled == nil || !*a.Enabled {
				t.Error("toggle action")
			}
			signal(redraw)
			signal(dismiss)
		})
		if err != nil || !visited || ctx.Err() != nil || active.Load() != nil {
			t.Errorf("hidden window: %v / %v", err, ctx.Err())
		}
		cancel()
	}
}
