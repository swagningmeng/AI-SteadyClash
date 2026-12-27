// Package engine defines the boundary between the sidecar, business probes,
// scheduler and local controls. No API keys or subscription URLs in status data.
package engine

import (
	"context"
	"net/url"
	"time"

	"aisteadyclash/internal/configgen"
	"aisteadyclash/internal/mihomo"
)

type Telemetry interface {
	WatchLogs(context.Context, func(mihomo.Log) error) error
	WatchConnections(context.Context, time.Duration, func([]mihomo.Connection) error) error
	Connections(context.Context) ([]mihomo.Connection, error)
}

// Run a complete probe inside the callback, using a fresh HTTP transport.
// The authenticated local proxy URL and pooled connections must not escape.
type ProbeRouter interface {
	WithProbe(context.Context, configgen.Node, func(*url.URL) error) error
}

type Router interface {
	ProbeRouter
	Lock(context.Context, configgen.Node) error
	Current(context.Context) (string, error)
	CloseStalled(ctx context.Context, old string, ids []string) error
}

type Result struct {
	Node                        configgen.Node
	Country                     string
	Latency                     time.Duration
	TraceOK, OpenAIOK, GoogleOK bool
	CheckedAt                   time.Time
	Reason                      string
}

type Prober interface {
	Check(context.Context, configgen.Node) (Result, error)
	Alive(context.Context, configgen.Node) (string, error)
}

type Policy struct {
	Regions      []string
	Denied       []string
	LockedRegion string
}

func Defaults() Policy {
	return Policy{Regions: []string{"US", "SG", "JP", "TW"}, Denied: []string{"HK", "MO", "CN", "RU"}}
}

type Status struct {
	Current, Country, State string
	LastError               string
	Active                  bool
	ChangedAt               time.Time
	Cooldowns               map[string]time.Time
	Candidates              []Result
	Policy                  Policy
	Mode                    configgen.Mode
}

type Scheduler interface {
	Run(context.Context) error
	SetPolicy(context.Context, Policy) error
	SetNodes(context.Context, []configgen.Node) error
	NextInRegion(context.Context) error
	Snapshot() Status
}
