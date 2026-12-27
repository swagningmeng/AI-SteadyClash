package configgen

import (
	"context"
	"errors"
	"os"
	"path/filepath"
)

// Checker is implemented by *mihomo.Process.
type Checker interface {
	Check(context.Context, string) error
}

// Stage writes a private candidate next to the final file. On success the
// caller owns the file and should defer os.Remove(path), even after a rename.
func (c Config) Stage(ctx context.Context, dir string, core Checker) (string, error) {
	if dir == "" || len(c.YAML) == 0 || core == nil {
		return "", errors.New("missing configuration, directory or validator")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, ".candidate-*.yaml")
	if err != nil {
		return "", err
	}
	path := f.Name()
	if err = protect(f); err == nil {
		_, err = f.Write(c.YAML)
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = core.Check(ctx, path)
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}
