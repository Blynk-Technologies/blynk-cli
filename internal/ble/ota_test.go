package ble

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"strings"
	"testing"
)

// fakeOTADevice mirrors provisioning_ota.c: raw chunks collect in a 4096-
// byte pending buffer, ota_block_apply checks offset and CRC before
// committing, ota_finish checks the whole digest.
type fakeOTADevice struct {
	t        *testing.T
	in       chan []byte
	maxChunk int
	maxBlock int

	running  bool
	sha      string
	size     int
	received []byte
	pending  []byte

	corruptChunks int  // drop this many raw chunks (as a lossy link would)
	failFinish    bool // report a digest mismatch on ota_finish
	dropStartOK   bool // start the update but lose the reply, as when the erase drops the link
	chunkSizes    []int
	starts        []map[string]any
}

func newFakeOTASession(t *testing.T) (*Session, *fakeOTADevice) {
	f := &fakeOTADevice{t: t, in: make(chan []byte, 32), maxChunk: 100, maxBlock: 4}
	s := &Session{in: f.in, MTU: 247}
	s.write = func(b []byte) error {
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("wrote invalid JSON %q: %v", b, err)
		}
		f.handle(m)
		return nil
	}
	s.writeRaw = func(b []byte) error {
		f.chunkSizes = append(f.chunkSizes, len(b))
		if f.corruptChunks > 0 {
			f.corruptChunks--
			return nil
		}
		if len(f.pending)+len(b) > f.maxChunk*f.maxBlock {
			t.Fatalf("pending buffer overflow: %d + %d", len(f.pending), len(b))
		}
		f.pending = append(f.pending, b...)
		return nil
	}
	return s, f
}

func (f *fakeOTADevice) reply(format string, args ...any) {
	f.in <- []byte(fmt.Sprintf(format, args...))
}

func (f *fakeOTADevice) handle(m map[string]any) {
	switch m["t"] {
	case "firmware":
		f.reply(`{"t":"firmware","version":"1.0.6","build":"Dec  3 2026 10:00:00","target":"esp32s3","SDK":"v5.4","part":1966080,"app":1203456,"md5":"0123456789abcdef0123456789abcdef"}`)
	case "ota_get_info":
		if f.running {
			sum := sha256.Sum256(f.received)
			f.reply(`{"t":"ota_info","max_chunk":%d,"max_block":%d,"offset":%d,"sha256":%q}`,
				f.maxChunk, f.maxBlock, len(f.received), base64.StdEncoding.EncodeToString(sum[:]))
		} else {
			f.reply(`{"t":"ota_info","max_chunk":%d,"max_block":%d}`, f.maxChunk, f.maxBlock)
		}
	case "ota_start":
		f.starts = append(f.starts, m)
		offset, size := int(m["offset"].(float64)), int(m["size"].(float64))
		sha := m["sha256"].(string)
		switch {
		case f.running && sha == f.sha:
			if offset != len(f.received) {
				f.reply(`{"t":"ota_start_fail","msg":"offset not matching"}`)
				return
			}
		case offset != 0:
			f.reply(`{"t":"ota_start_fail","msg":"offset not matching"}`)
			return
		default:
			f.running, f.sha, f.size, f.received = true, sha, size, nil
		}
		f.pending = nil
		if f.dropStartOK {
			f.dropStartOK = false
			return
		}
		f.reply(`{"t":"ota_start_ok"}`)
	case "ota_block_apply":
		offset := int(m["offset"].(float64))
		block := f.pending
		f.pending = nil
		if offset != len(f.received) {
			f.running = false
			f.reply(`{"t":"ota_fail","msg":"block offset invalid"}`)
			return
		}
		if fmt.Sprintf("%08x", crc32.ChecksumIEEE(block)) != m["crc"] {
			f.reply(`{"t":"ota_block_fail","msg":"block crc invalid"}`)
			return
		}
		f.received = append(f.received, block...)
		f.reply(`{"t":"ota_block_ok"}`)
	case "ota_finish":
		sum := sha256.Sum256(f.received)
		if f.failFinish || base64.StdEncoding.EncodeToString(sum[:]) != f.sha {
			f.reply(`{"t":"ota_fail","msg":"verification failed"}`)
			return
		}
		f.reply(`{"t":"ota_ok"}`)
	}
}

func testImage(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i * 7)
	}
	return b
}

func TestFlashHappyPath(t *testing.T) {
	s, f := newFakeOTASession(t)
	image := testImage(1234) // 3 full 400-byte blocks plus a 34-byte tail

	var last int
	if err := s.Flash(ctx(t), image, false, func(done, total int) { last = done }); err != nil {
		t.Fatalf("Flash: %v", err)
	}
	if !bytes.Equal(f.received, image) {
		t.Fatalf("device received %d bytes, want the %d-byte image", len(f.received), len(image))
	}
	if last != len(image) {
		t.Errorf("last progress = %d, want %d", last, len(image))
	}
	for _, n := range f.chunkSizes {
		if n > f.maxChunk {
			t.Errorf("chunk of %d bytes exceeds max_chunk %d", n, f.maxChunk)
		}
	}
	if f.starts[0]["name"] != "firmware.bin" {
		t.Errorf("name = %v, want firmware.bin", f.starts[0]["name"])
	}
	if sha := f.starts[0]["sha256"].(string); len(sha) != 44 {
		t.Errorf("sha256 %q isn't 44-char base64", sha)
	}
}

func TestFlashResendsCorruptBlock(t *testing.T) {
	s, f := newFakeOTASession(t)
	f.corruptChunks = 1
	image := testImage(900)
	if err := s.Flash(ctx(t), image, false, nil); err != nil {
		t.Fatalf("Flash: %v", err)
	}
	if !bytes.Equal(f.received, image) {
		t.Fatal("image didn't arrive intact after a resend")
	}
}

func TestFlashGivesUpOnPersistentlyBadBlock(t *testing.T) {
	s, f := newFakeOTASession(t)
	f.corruptChunks = 1000
	err := s.Flash(ctx(t), testImage(900), false, nil)
	if err == nil || !strings.Contains(err.Error(), "block crc invalid") {
		t.Fatalf("err = %v, want one naming the device's reason", err)
	}
}

func TestFlashResumesInterruptedUpdate(t *testing.T) {
	s, f := newFakeOTASession(t)
	image := testImage(2000)
	sum := sha256.Sum256(image)
	f.running, f.sha, f.size, f.received = true, base64.StdEncoding.EncodeToString(sum[:]), len(image), image[:800]

	var first = -1
	if err := s.Flash(ctx(t), image, false, func(done, _ int) {
		if first < 0 {
			first = done
		}
	}); err != nil {
		t.Fatalf("Flash: %v", err)
	}
	if got := f.starts[0]["offset"].(float64); got != 800 {
		t.Errorf("ota_start offset = %v, want 800 (resume)", got)
	}
	if first != 800 {
		t.Errorf("first progress = %d, want 800", first)
	}
	if !bytes.Equal(f.received, image) {
		t.Fatal("resumed image didn't arrive intact")
	}
}

func TestFlashStartsOverForDifferentImage(t *testing.T) {
	s, f := newFakeOTASession(t)
	f.running, f.sha, f.received = true, strings.Repeat("x", 44), bytes.Repeat([]byte{0xff}, 800)
	image := testImage(1000)
	if err := s.Flash(ctx(t), image, false, nil); err != nil {
		t.Fatalf("Flash: %v", err)
	}
	if len(f.starts) != 1 || f.starts[0]["offset"].(float64) != 0 {
		t.Errorf("starts = %v, want one at offset 0 for a different image", f.starts)
	}
	if !bytes.Equal(f.received, image) {
		t.Fatal("image didn't arrive intact")
	}
}

// Same first 800 bytes, different whole image: the resume looks valid
// from ota_info but the device refuses it, so start over.
func TestFlashStartsOverWhenResumeRefused(t *testing.T) {
	s, f := newFakeOTASession(t)
	f.running, f.sha, f.received = true, strings.Repeat("x", 44), testImage(800)
	image := testImage(1000)
	if err := s.Flash(ctx(t), image, false, nil); err != nil {
		t.Fatalf("Flash: %v", err)
	}
	if len(f.starts) != 2 || f.starts[0]["offset"].(float64) != 800 || f.starts[1]["offset"].(float64) != 0 {
		t.Errorf("starts = %v, want a refused resume at 800 then a fresh start", f.starts)
	}
	if !bytes.Equal(f.received, image) {
		t.Fatal("image didn't arrive intact")
	}
}

func TestFlashVerificationFailure(t *testing.T) {
	s, f := newFakeOTASession(t)
	f.failFinish = true
	err := s.Flash(ctx(t), testImage(500), false, nil)
	if err == nil || !strings.Contains(err.Error(), "verification failed") {
		t.Fatalf("err = %v, want the device's verification failure", err)
	}
}

func TestFlashWithoutRawCharacteristic(t *testing.T) {
	s, _ := newFakeSession(t, 517, gatewayReplies)
	if err := s.Flash(ctx(t), testImage(10), false, nil); !errors.Is(err, ErrOTAUnsupported) {
		t.Fatalf("err = %v, want ErrOTAUnsupported", err)
	}
}

func TestFirmware(t *testing.T) {
	s, _ := newFakeOTASession(t)
	fw, err := s.Firmware(ctx(t))
	if err != nil || fw.Version != "1.0.6" || fw.Target != "esp32s3" {
		t.Fatalf("fw=%+v err=%v", fw, err)
	}
}

// Seen on an ESP32-C3 (2026-12-06): the erase on a fresh ota_start drops
// the link, so the reply never arrives, but the device has started the
// update; reconnecting and calling Flash again resumes it at once.
func TestFlashLostStartReplyIsLinkLostAndRetryResumes(t *testing.T) {
	s, f := newFakeOTASession(t)
	f.dropStartOK = true
	image := testImage(900)

	err := s.Flash(ctx(t), image, false, nil)
	if !LinkLost(err) {
		t.Fatalf("err = %v, want one LinkLost recognises", err)
	}
	if err := s.Flash(ctx(t), image, false, nil); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if len(f.starts) != 2 || f.starts[1]["offset"].(float64) != 0 {
		t.Errorf("starts = %v, want the retry to resume the started update", f.starts)
	}
	if !bytes.Equal(f.received, image) {
		t.Fatal("image didn't arrive intact after the retry")
	}
}

func TestDeviceRefusalIsNotLinkLost(t *testing.T) {
	s, f := newFakeOTASession(t)
	f.failFinish = true
	if err := s.Flash(ctx(t), testImage(500), false, nil); err == nil || LinkLost(err) {
		t.Fatalf("err = %v, want a refusal LinkLost rejects", err)
	}
}
