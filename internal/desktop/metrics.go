package desktop

import (
	"cmp"
	"context"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"aisteadyclash/internal/configgen"
	"aisteadyclash/internal/mihomo"
)

// Sample is measured in bytes/second. Flow totals are bytes since connection
// creation. Details holds only a detached copy of the data shown by the UI.
type Sample struct{ Up, Down int64 }
type Flow struct {
	Name, Route string
	Up, Down    int64
	AI          bool
}
type Details struct {
	Traffic []Sample // oldest first
	Flows   []Flow
	Logs    []string // newest first
}

type metrics struct {
	poll        sync.Mutex
	at          time.Time
	previous    map[string]Sample
	history     [45]Sample
	head, count int

	// App events must never wait for a telemetry HTTP request.
	logMu        sync.Mutex
	events       [80]string
	newest, kept int
}

// Never send raw Mihomo logs to the desktop. Only short app-generated
// messages belong here. Drop accidental paths, URLs and credential-like text
// as a whole rather than trying to guess the end of a secret value.
var sensitiveLabel = regexp.MustCompile(`(?i)(https?:|authorization|bearer|password|passwd|token|api[ _-]?key|secret|[a-z0-9_-]{32,}|[\\/@?=#%]|[[:cntrl:]])`)

func (app *App) record(msg string) {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return
	}
	if len(msg) > 512 || sensitiveLabel.MatchString(msg) {
		msg = "已隐藏可能含有敏感信息的事件"
	}
	m := &app.metrics
	m.logMu.Lock()
	defer m.logMu.Unlock()
	m.newest = (m.newest + len(m.events) - 1) % len(m.events)
	m.events[m.newest] = time.Now().Format("15:04:05") + "  " + msg
	m.kept = min(m.kept+1, len(m.events))
}

func (m *metrics) logs() []string {
	m.logMu.Lock()
	defer m.logMu.Unlock()
	log := make([]string, m.kept)
	for i := range log {
		log[i] = m.events[(m.newest+i)%len(m.events)]
	}
	return log
}

func flowName(md mihomo.ConnectionMetadata) string {
	if h := md.Host; h != "" && len(h) <= 253 && !sensitiveLabel.MatchString(h) &&
		strings.IndexFunc(h, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '.' && r != '-' && r != '_'
		}) < 0 {
		if n, err := md.Port.Int64(); err == nil && n > 0 && n < 65536 {
			return h + ":" + md.Port.String()
		}
		return h
	}
	if p := md.Process; len(p) <= 192 && strings.HasSuffix(strings.ToLower(p), ".exe") &&
		!strings.Contains(p, ":") && !sensitiveLabel.MatchString(p) {
		return p
	}
	return "未知连接"
}

func flowRoute(chains []string) string {
	if len(chains) == 0 {
		return "未匹配"
	}
	route := chains[max(0, len(chains)-2):]
	for _, name := range route {
		if len(name) > 256 || sensitiveLabel.MatchString(name) {
			return "已隐藏"
		}
	}
	return strings.Join(route, " · ")
}

func bytesPerSecond(bytes, seconds float64) int64 {
	if seconds <= 0 || bytes <= 0 {
		return 0
	}
	n := bytes / seconds
	if n >= math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(math.Round(n))
}

// Each tracker has its own counters. A closed connection vanishes without
// subtracting its prior total. A newly seen ID contributes from zero. Rebase
// on the first reading and after the window has been hidden for a while.
func (m *metrics) sample(now time.Time, rows []mihomo.Connection) []Flow {
	elapsed := now.Sub(m.at)
	if m.at.IsZero() || elapsed > 5*time.Second || elapsed <= 0 {
		m.previous = nil
		m.head, m.count = 0, 0
	}
	next := make(map[string]Sample, len(rows))
	flows := make([]Flow, 0, len(rows))
	var up, down float64
	for _, row := range rows {
		if _, seen := next[row.ID]; seen || row.ID == "" {
			continue
		}
		v := Sample{max(0, row.Upload), max(0, row.Download)}
		next[row.ID] = v
		if m.previous != nil {
			old := m.previous[row.ID]
			up += float64(max(0, v.Up-old.Up))
			down += float64(max(0, v.Down-old.Down))
		}
		flows = append(flows, Flow{Name: flowName(row.Metadata), Route: flowRoute(row.Chains), Up: v.Up, Down: v.Down, AI: slices.Contains(row.Chains, configgen.AIGroup)})
	}
	m.at, m.previous = now, next
	m.history[m.head] = Sample{bytesPerSecond(up, elapsed.Seconds()), bytesPerSecond(down, elapsed.Seconds())}
	m.head = (m.head + 1) % len(m.history)
	m.count = min(m.count+1, len(m.history))
	// Mihomo enumerates a map; avoid shuffling the visible pages on every
	// frame. Keep AI traffic first, then group equal destinations and routes.
	slices.SortFunc(flows, func(a, b Flow) int {
		if a.AI != b.AI {
			if a.AI {
				return -1
			}
			return 1
		}
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.Route, b.Route), cmp.Compare(b.Down, a.Down), cmp.Compare(b.Up, a.Up))
	})
	return flows
}

// Details performs just one loopback GET per visible-window refresh. It owns
// no timers or goroutines, and no destinations are retained between frames.
func (app *App) Details(ctx context.Context) Details {
	m := &app.metrics
	m.poll.Lock()
	defer m.poll.Unlock()
	var d Details
	if v := app.view.Load(); v != nil && v.feed != nil {
		if ctx.Err() == nil {
			rows, err := v.feed.Connections(ctx)
			if err == nil && ctx.Err() == nil && app.view.Load() == v {
				d.Flows = m.sample(time.Now(), rows)
			}
		}
	} else {
		m.at = time.Time{}
		m.previous = nil
		m.head, m.count = 0, 0
	}
	d.Traffic = make([]Sample, m.count)
	for i := range d.Traffic {
		d.Traffic[i] = m.history[(m.head+len(m.history)-m.count+i)%len(m.history)]
	}
	d.Logs = m.logs()
	return d
}
