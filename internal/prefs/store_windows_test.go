package prefs

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"golang.org/x/sys/windows"
)

func TestEncryptedSettings(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "工作目录")
	path := filepath.Join(dir, fileName)
	s := Defaults()
	s.Source = "https://example.invalid/subscribe?token=private-test-string"
	s.DailyAuto = true
	s.Processes = []string{"example.exe"}
	for _, lock := range []string{"US", "JP"} {
		s.Locked = lock
		if err := Save(dir, s); err != nil {
			t.Fatal(err)
		}
		got, err := Load(dir)
		if err != nil || !reflect.DeepEqual(s, got) {
			t.Fatal("DPAPI round trip", err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil || bytes.Contains(data, []byte("private-test-string")) || bytes.Contains(data, []byte("example.exe")) {
		t.Fatal("missing or unprotected settings", err)
	}
	s.Locked = "CN"
	if err = Save(dir, s); err == nil {
		t.Fatal("accepted invalid update")
	}
	if got, err := Load(dir); err != nil || got.Locked != "JP" {
		t.Fatal("lost last good settings", err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatal("temporary file left behind", err)
	}
	data[len(data)-1] ^= 1
	for _, invalid := range [][]byte{data, {}, make([]byte, maxBytes+1)} {
		if err = os.WriteFile(path, invalid, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err = Load(dir); err == nil {
			t.Fatal("damaged settings accepted")
		}
	}
}

func TestFailedReplaceKeepsPriorSettings(t *testing.T) {
	dir := t.TempDir()
	settings := Defaults()
	settings.Source = "https://example.invalid/"
	if err := Save(dir, settings); err != nil {
		t.Fatal(err)
	}
	path, err := windows.UTF16PtrFromString(filepath.Join(dir, fileName))
	if err != nil {
		t.Fatal(err)
	}
	// Deliberately deny FILE_SHARE_DELETE to force replacement to fail.
	h, err := windows.CreateFile(path, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil,
		windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	settings.Locked = "JP"
	err = Save(dir, settings)
	windows.CloseHandle(h)
	if err == nil {
		t.Fatal("replaced an exclusively locked record")
	}
	if got, err := Load(dir); err != nil || got.Locked != "" {
		t.Fatal("original settings lost after failed rename", err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatal("temporary file left behind", err)
	}
}
