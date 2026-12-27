package configgen_test

import (
	"context"
	"os"
	"testing"
	"time"

	"aisteadyclash/internal/configgen"
	"aisteadyclash/internal/mihomo"
)

// Set MIHOMO_EXE to an official binary. -t parses the TUN mode but never
// activates it. Test inputs only contain local fixtures.
func TestCoreParsesBothModes(t *testing.T) {
	exe := os.Getenv("MIHOMO_EXE")
	if exe == "" {
		t.Skip("set MIHOMO_EXE for real core validation")
	}
	data, err := os.ReadFile("../../examples/local.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []configgen.Mode{configgen.System, configgen.TUN} {
		t.Run(string(m), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			o := configgen.Defaults()
			o.Mode = m
			o.Processes = []string{"agent helper.exe"}
			cfg, err := configgen.Compile(data, o)
			if err != nil {
				t.Fatal(err)
			}
			proc := &mihomo.Process{Executable: exe, Dir: t.TempDir()}
			file, err := cfg.Stage(ctx, proc.Dir, proc)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.Remove(file); err != nil {
				t.Fatal(err)
			}
		})
	}
}
