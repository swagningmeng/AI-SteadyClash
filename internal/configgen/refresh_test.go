package configgen

import (
	"bytes"
	"strings"
	"testing"
)

func TestRefreshPinsOnlyTheExistingRoute(t *testing.T) {
	opts := Defaults()
	cold, err := Compile([]byte(sample), opts)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := CompileRefresh([]byte(sample), opts, cold.Nodes[0])
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(cold.YAML, kept.YAML) || !bytes.Contains(kept.LiveYAML, []byte("default-selected: US / 01")) {
		t.Fatal("hot selection leaked into cold file or was lost")
	}
	changed := strings.Replace(sample, "1111", "2222", 1)
	updated, err := CompileRefresh([]byte(changed), opts, cold.Nodes[0])
	if err != nil {
		t.Fatal(err)
	}
	if updated.LiveYAML != nil || updated.Nodes[0] == cold.Nodes[0] {
		t.Fatal("changed upstream kept a stale authorization")
	}
}
