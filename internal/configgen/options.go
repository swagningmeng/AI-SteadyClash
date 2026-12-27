// Package configgen imports only outbound nodes and constructs all policy locally.
package configgen

import (
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

const (
	AIGroup     = "AI-稳流锁区组"
	ProbeGroup  = "AI-逐节点测速池"
	DailyGroup  = "日常通用分流组"
	Blocked     = "REJECT"
	ProbeCount  = 5
	RuntimeName = "runtime-config.yaml"
)

type Mode string

const (
	System Mode = "system"
	TUN    Mode = "tun"
)

// Options lives for one sidecar session. Reuse it for refreshes so authenticated
// requests and probe URLs remain valid. Never send this structure to the UI.
type Options struct {
	Mode           Mode
	MixedPort      int
	ControllerPort int
	ProbeBase      int
	Processes      []string
	Secret         string `json:"-"`
	ProbePassword  string `json:"-"`
	// ManualDaily disables even Mihomo's initial non-AI URL test.
	ManualDaily bool
}

func Defaults() Options {
	return Options{
		Mode: System, MixedPort: 7890, ControllerPort: 19090, ProbeBase: 19100,
		Secret: rand.Text() + rand.Text(), ProbePassword: rand.Text() + rand.Text(),
	}
}

func address(port int) string        { return "127.0.0.1:" + strconv.Itoa(port) }
func (o Options) Controller() string { return address(o.ControllerPort) }
func (o Options) Mixed() string      { return address(o.MixedPort) }

type Lane struct {
	Group    string
	Address  string
	Password string `json:"-"`
}

// URL is for http.Transport.Proxy only. Never log it.
func (l Lane) URL() *url.URL {
	return &url.URL{Scheme: "http", Host: l.Address, User: url.UserPassword("probe", l.Password)}
}

func (o Options) Lanes() [ProbeCount]Lane {
	var lanes [ProbeCount]Lane
	for i := range lanes {
		name := ProbeGroup
		if i > 0 {
			name += fmt.Sprintf("-%d", i+1)
		}
		lanes[i] = Lane{Group: name, Address: address(o.ProbeBase + i), Password: o.ProbePassword}
	}
	return lanes
}

func (o Options) validate() error {
	if o.Mode != System && o.Mode != TUN {
		return errors.New("invalid mode: expected system or tun")
	}
	if o.ProbeBase < 1 || o.ProbeBase > 65536-ProbeCount {
		return errors.New("invalid range for probe ports")
	}
	used := map[int]bool{17890: true}
	ports := []int{o.MixedPort, o.ControllerPort}
	for i := range ProbeCount {
		ports = append(ports, o.ProbeBase+i)
	}
	for _, port := range ports {
		if port < 1 || port > 65535 || used[port] {
			return fmt.Errorf("invalid or conflicting port %d", port)
		}
		used[port] = true
	}
	for _, v := range []string{o.Secret, o.ProbePassword} {
		if len(v) < 26 || len(v) > 128 || strings.IndexFunc(v, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_')
		}) != -1 {
			return errors.New("use independent random session credentials from configgen.Defaults")
		}
	}
	if o.Secret == o.ProbePassword {
		return errors.New("controller and probe credentials must differ")
	}
	return nil
}
