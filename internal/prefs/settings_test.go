package prefs

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestDefaultsAndNormalize(t *testing.T) {
	dir := t.TempDir()
	s := Defaults()
	if !slices.Equal(s.Regions, []string{"US", "SG", "JP", "TW"}) || s.MixedPort != 7890 ||
		s.DailyAuto || s.RefreshHours != 0 || s.Processes == nil || s.Source != "" {
		t.Fatal("unexpected fresh settings")
	}
	got, err := Load(dir)
	if err != nil || !reflect.DeepEqual(s, got) {
		t.Fatal("missing settings should use defaults", err)
	}
	s.Source = "  HTTPS://example.invalid/route?token=secret%2fvalue  "
	s.Locked = " jp "
	s.Regions = []string{" tw", "jp", "TW"}
	s.Processes = []string{"Antigravity.exe", "", "  网关.exe ", "网关.exe", "antigravity.exe"}
	s.RefreshHours = 168
	normalized, err := s.Normalize(dir)
	if err != nil || normalized.Source != "https://example.invalid/route?token=secret%2fvalue" ||
		normalized.Locked != "JP" || !slices.Equal(normalized.Regions, []string{"TW", "JP"}) ||
		!slices.Equal(normalized.Processes, []string{"网关.exe"}) {
		t.Fatal("normalization failed", err)
	}
	if s.Processes[0] != "Antigravity.exe" || s.Regions[0] != " tw" {
		t.Fatal("modified caller's settings")
	}
	plain, err := json.Marshal(normalized)
	if err != nil || bytes.Contains(plain, []byte("secret")) {
		t.Fatal("source exposed through public JSON")
	}
	s.Source = filepath.Join(dir, "机场.yml")
	if _, err = s.Normalize(dir); err != nil {
		t.Fatal(err)
	}
}

func TestRejectUnsafeSettings(t *testing.T) {
	dir := t.TempDir()
	s := Defaults()
	for _, src := range []string{"", "file.yaml", "http://secret.invalid", "https://secret@example.invalid",
		"https://secret.invalid:70000", "https://secret.invalid/#fragment", "https://secret.invalid/\x00",
		"https://secret.invalid/" + strings.Repeat("x", 8193), filepath.Join(dir, "secret.txt"),
		filepath.Join(dir, "RUNTIME-config.yaml"), `\\secret\share\source.yaml`, `\\?\C:\secret.yaml`,
	} {
		s.Source = src
		if _, err := s.Normalize(dir); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal("unsafe source accepted or exposed")
		}
	}
	s.Source = "https://example.invalid/"
	for _, port := range []int{0, 1023, 65536, 17890, 19090, 19100, 19104} {
		s.MixedPort = port
		if _, err := s.Normalize(dir); err == nil {
			t.Error("port accepted", port)
		}
	}
	s.MixedPort = 7890
	for _, regions := range [][]string{nil, {"CN"}, {"us", "hk"}, {"ru"}, {"MO"}, {"XX"}} {
		s.Regions = regions
		if _, err := s.Normalize(dir); err == nil {
			t.Error("regions accepted", regions)
		}
	}
	s.Regions = []string{"SG"}
	s.Locked = "US"
	if _, err := s.Normalize(dir); err == nil {
		t.Fatal("lock outside allowed regions")
	}
	s.Locked = ""
	s.Processes = []string{"secret,REJECT.exe"}
	if _, err := s.Normalize(dir); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatal("rule injection accepted or exposed")
	}
	s.Processes = nil
	s.RefreshHours = 169
	if _, err := s.Normalize(dir); err == nil {
		t.Fatal("invalid refresh interval")
	}
}
