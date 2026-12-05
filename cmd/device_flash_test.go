package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTemp(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadFirmwareImage(t *testing.T) {
	esp := append([]byte{0xE9}, make([]byte, 99)...)

	if img, compressed, err := readFirmwareImage(writeTemp(t, "fw.bin", esp)); err != nil || compressed || len(img) != 100 {
		t.Errorf(".bin: len=%d compressed=%v err=%v", len(img), compressed, err)
	}
	// Compressed images don't start with the ESP magic byte.
	if _, compressed, err := readFirmwareImage(writeTemp(t, "fw.bin.hs", []byte{0x12, 0x34})); err != nil || !compressed {
		t.Errorf(".bin.hs: compressed=%v err=%v", compressed, err)
	}

	cases := map[string]struct {
		name string
		data []byte
		want string
	}{
		"wrong extension": {"docker-compose.yml", esp, ".bin or .bin.hs"},
		"not an ESP app":  {"fw.bin", []byte("PK\x03\x04"), "0xE9"},
		"empty":           {"fw.bin", nil, "empty"},
	}
	for label, c := range cases {
		_, _, err := readFirmwareImage(writeTemp(t, c.name, c.data))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want one mentioning %q", label, err, c.want)
		}
	}
}

func TestFlashProgressRedrawsOncePerPercent(t *testing.T) {
	b := newFlashProgress()
	redraws := 0
	for done := 0; done <= 1000; done += 5 {
		before := b.lastPct
		b.update(done, 1000)
		if b.lastPct != before {
			redraws++
		}
	}
	if redraws != 101 {
		t.Errorf("redraws = %d, want 101 (0%%..100%%)", redraws)
	}
}
