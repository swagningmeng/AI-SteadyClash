package desktop

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"aisteadyclash/internal/configgen"
	"aisteadyclash/internal/engine"
	"aisteadyclash/internal/mihomo"
)

type metricsFeed struct {
	engine.Telemetry
	rows  []mihomo.Connection
	calls int
}

func (f *metricsFeed) Connections(context.Context) ([]mihomo.Connection, error) {
	f.calls++
	return f.rows, nil
}

func TestDetailsRatesAndVisibility(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		app := &App{}
		f := &metricsFeed{rows: []mihomo.Connection{
			{ID: "stable", Upload: 100, Download: 200, Chains: []string{"JP-1", configgen.AIGroup}},
			{ID: "closed", Upload: 60000, Download: 60000},
		}}
		app.view.Store(&view{feed: f})
		ctx := t.Context()
		first := app.Details(ctx)
		if len(first.Traffic) != 1 || first.Traffic[0] != (Sample{}) || !first.Flows[0].AI || first.Flows[1].AI {
			t.Fatalf("first sample %+v", first)
		}
		time.Sleep(2 * time.Second)
		f.rows = []mihomo.Connection{
			{ID: "stable", Upload: 200, Download: 500},
			{ID: "new", Upload: 30, Download: 100},
		}
		second := app.Details(ctx)
		if got := second.Traffic[1]; got != (Sample{65, 200}) {
			t.Fatal(got)
		}
		second.Traffic[1] = Sample{}
		time.Sleep(time.Second)
		f.rows[0].Upload = 1
		third := app.Details(ctx)
		if len(third.Traffic) != 3 || third.Traffic[1].Up != 65 || third.Traffic[2] != (Sample{}) || f.calls != 3 {
			t.Fatal(third, f.calls)
		}
		for i := 1; i <= 50; i++ {
			time.Sleep(time.Second)
			f.rows[0].Upload += int64(i)
			third = app.Details(ctx)
		}
		if len(third.Traffic) != 45 || third.Traffic[0].Up != 6 || third.Traffic[44].Up != 50 {
			t.Fatal(third.Traffic)
		}
		time.Sleep(time.Hour)
		if f.calls != 53 {
			t.Fatal("hidden window still polling")
		}
		if len(app.Details(ctx).Traffic) != 1 {
			t.Fatal("long gap not rebased")
		}
		app.view.Store(&view{})
		if d := app.Details(ctx); len(d.Traffic) != 0 || len(d.Flows) != 0 {
			t.Fatal(d)
		}
	})
}

func TestDetailsRedactionAndRetention(t *testing.T) {
	app := &App{}
	for i := range 83 {
		app.record(fmt.Sprintf("事件 %d", i))
	}
	app.record("https://host.invalid/?token=hidden")
	app.record("Authorization: Bearer hidden")
	app.record("C:\\hidden\\config.yaml")
	d := app.Details(t.Context())
	if len(d.Logs) != 80 || !strings.HasSuffix(d.Logs[3], "事件 82") || !strings.HasSuffix(d.Logs[79], "事件 6") || strings.Contains(strings.Join(d.Logs, " "), "hidden") {
		t.Fatal(d.Logs)
	}
	d.Logs[3] = "mutated"
	if app.Details(t.Context()).Logs[3] == "mutated" {
		t.Fatal("shared log slice")
	}

	var rows []mihomo.Connection
	if err := json.Unmarshal([]byte(`[
        {"id":"a","metadata":{"host":"chatgpt.com","destinationPort":"443","processPath":"hidden"}},
        {"id":"b","metadata":{"host":"invalid?hidden","destinationPort":443,"process":"Antigravity.exe"},"chains":["https://hidden","daily"]},
        {"id":"c","metadata":{"process":"C:\\hidden\\proc.exe"}}
    ]`), &rows); err != nil {
		t.Fatal(err)
	}
	app.view.Store(&view{feed: &metricsFeed{rows: rows}})
	f := app.Details(t.Context()).Flows
	if len(f) != 3 || f[0].Name != "Antigravity.exe" || f[1].Name != "chatgpt.com:443" || strings.Contains(fmt.Sprint(f), "hidden") {
		t.Fatal(f)
	}
}
