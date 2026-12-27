package prefs

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

const (
	fileName = "settings.dpapi"
	maxBytes = 256 << 10
)

// Only the encrypted disk representation can include the source. Standard
// JSON encoding of Settings deliberately omits it.
type record struct {
	Version int      `json:"version"`
	Source  string   `json:"source"`
	Options Settings `json:"options"`
}

var (
	errRead  = errors.New("无法读取本地设置，请检查配置目录权限")
	errOpen  = errors.New("无法解密或解析本地设置，请确认使用了原 Windows 用户账户")
	errWrite = errors.New("无法写入本地设置，请检查配置目录权限和剩余空间")
)

// Load returns defaults only for a missing file. Never silently replace a
// damaged record or settings encrypted by another Windows account.
func Load(dir string) (Settings, error) {
	if dir == "" {
		return Settings{}, errRead
	}
	f, err := os.Open(filepath.Join(dir, fileName))
	if errors.Is(err, os.ErrNotExist) {
		return Defaults(), nil
	}
	if err != nil {
		return Settings{}, errRead
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if errors.Join(err, f.Close()) != nil {
		return Settings{}, errRead
	}
	if len(data) == 0 || len(data) > maxBytes {
		return Settings{}, errOpen
	}
	plain, err := protect(data, false)
	if err != nil {
		return Settings{}, errOpen
	}
	defer clear(plain)
	var rec record
	if json.Unmarshal(plain, &rec) != nil || rec.Version != 1 {
		return Settings{}, errOpen
	}
	rec.Options.Source = rec.Source
	return rec.Options.Normalize(dir)
}

// Save validates and encrypts before any disk writes. The temporary file
// contains only ciphertext, and is replaced on the same filesystem.
func Save(dir string, s Settings) error {
	if dir == "" {
		return errWrite
	}
	normalized, err := s.Normalize(dir)
	if err != nil {
		return err
	}
	plain, err := json.Marshal(record{Version: 1, Source: normalized.Source, Options: normalized})
	if err != nil {
		return errWrite
	}
	defer clear(plain)
	sealed, err := protect(plain, true)
	if err != nil || len(sealed) == 0 || len(sealed) > maxBytes {
		return errors.New("无法使用当前 Windows 用户账户加密设置")
	}
	if os.MkdirAll(dir, 0700) != nil {
		return errWrite
	}
	f, err := os.CreateTemp(dir, ".settings-*.dpapi")
	if err != nil {
		return errWrite
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(sealed); err == nil {
		err = f.Sync()
	}
	if errors.Join(err, f.Close()) != nil || os.Rename(f.Name(), filepath.Join(dir, fileName)) != nil {
		return errWrite
	}
	return nil
}
