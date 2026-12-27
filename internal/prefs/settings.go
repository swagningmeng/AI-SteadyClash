// Package prefs validates the tray application's durable preferences.
// System proxy and TUN leases belong to one session and are never restored
// by reading this file.
package prefs

import (
	"errors"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"aisteadyclash/internal/configgen"
	"aisteadyclash/internal/engine"
	"aisteadyclash/internal/prober"
)

type Settings struct {
	Source       string   `json:"-"`
	Regions      []string `json:"regions"`
	Locked       string   `json:"locked"`
	Processes    []string `json:"processes"`
	RefreshHours int      `json:"refreshHours"`
	DailyAuto    bool     `json:"dailyAuto"`
	MixedPort    int      `json:"mixedPort"`
}

func Defaults() Settings {
	return Settings{Regions: engine.Defaults().Regions, Processes: []string{}, MixedPort: configgen.Defaults().MixedPort}
}

// Normalize returns an independent value, preserving the user's priority
// order. No error contains a subscription address, local path or process.
func (s Settings) Normalize(dir string) (Settings, error) {
	source, err := normalizeSource(dir, s.Source)
	if err != nil {
		return Settings{}, err
	}
	s.Source = source
	if s.RefreshHours < 0 || s.RefreshHours > 168 {
		return Settings{}, errors.New("刷新间隔应为 0 到 168 小时，0 表示关闭")
	}
	core := configgen.Defaults()
	if s.MixedPort < 1024 || s.MixedPort > 65535 || s.MixedPort == 17890 ||
		s.MixedPort == core.ControllerPort || (s.MixedPort >= core.ProbeBase && s.MixedPort < core.ProbeBase+configgen.ProbeCount) {
		return Settings{}, errors.New("混合端口应在 1024 到 65535 之间，避开 17890、19090 和 19100 至 19104")
	}
	regions := make([]string, 0, min(249, len(s.Regions)))
	denied := engine.Defaults().Denied
	for _, item := range s.Regions {
		code := strings.ToUpper(strings.TrimSpace(item))
		if !prober.ValidCountry(code) {
			return Settings{}, errors.New("地区请填有效的 ISO 两字母国家或地区代码")
		}
		if slices.Contains(denied, code) {
			return Settings{}, errors.New("允许列表不能包含 HK、MO、CN 或 RU")
		}
		if !slices.Contains(regions, code) {
			regions = append(regions, code)
		}
	}
	if len(regions) == 0 {
		return Settings{}, errors.New("请至少选择一个允许地区")
	}
	s.Regions = regions
	s.Locked = strings.ToUpper(strings.TrimSpace(s.Locked))
	if s.Locked != "" && !slices.Contains(regions, s.Locked) {
		return Settings{}, errors.New("锁定地区必须在允许列表内")
	}
	processes := make([]string, 0, min(64, len(s.Processes)))
	for _, name := range s.Processes {
		name = strings.TrimSpace(name)
		if name == "" || strings.EqualFold(name, "Antigravity.exe") || slices.Contains(processes, name) {
			continue
		}
		if len(processes) >= 64 {
			return Settings{}, errors.New("最多可追加 64 个进程名")
		}
		processes = append(processes, name)
	}
	if err = configgen.ValidateProcesses(processes); err != nil {
		return Settings{}, errors.New("请填写 .exe 进程文件名，不能含路径或规则分隔符")
	}
	s.Processes = processes
	return s, nil
}

func normalizeSource(dir, source string) (string, error) {
	source = strings.TrimSpace(source)
	badSource := errors.New("请填写有效的 HTTPS 订阅地址或本地 YAML 文件绝对路径")
	if source == "" || len(source) > 8192 || !utf8.ValidString(source) || strings.IndexFunc(source, unicode.IsControl) != -1 {
		return "", badSource
	}
	if strings.Contains(source, "://") {
		u, err := url.Parse(source)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || strings.HasSuffix(u.Host, ":") {
			return "", badSource
		}
		if u.Port() != "" {
			port, err := strconv.ParseUint(u.Port(), 10, 16)
			if err != nil || port == 0 {
				return "", badSource
			}
		}
		// Keep the original escapes and query, including signed parameters.
		return "https" + source[len("https"):], nil
	}
	if !filepath.IsAbs(source) || strings.HasPrefix(strings.ReplaceAll(source, "\\", "/"), "//") {
		return "", badSource
	}
	file := filepath.Clean(source)
	if strings.Contains(file[len(filepath.VolumeName(file)):], ":") {
		return "", badSource
	}
	switch strings.ToLower(filepath.Ext(file)) {
	case ".yaml", ".yml":
	default:
		return "", badSource
	}
	runtimeFile, err := filepath.Abs(filepath.Join(dir, configgen.RuntimeName))
	if err != nil || strings.EqualFold(runtimeFile, file) {
		return "", errors.New("订阅源不能是程序生成的运行配置")
	}
	return file, nil
}
