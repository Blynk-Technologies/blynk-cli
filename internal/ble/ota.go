package ble

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"time"
)

// Bluetooth firmware update, as Edgent ESP-IDF implements it (branch
// ble_ota, provisioning_ota.c, 2026-12-02). Commands go over the usual RX
// characteristic; the image itself is written in chunks to a separate
// "raw" characteristic, a block at a time:
//
//	ota_get_info            -> ota_info {max_chunk, max_block[, offset, sha256]}
//	ota_start {name, sha256, offset, size} -> ota_start_ok | ota_start_fail
//	  raw chunks (<= max_chunk bytes, <= max_block of them)
//	  ota_block_apply {offset, crc} -> ota_block_ok | ota_block_fail (resend) | ota_fail
//	ota_finish              -> ota_ok, then the device reboots | ota_fail
//
// sha256 is the base64 SHA-256 of the bytes sent; crc is the block's
// CRC-32 (IEEE) as 8 hex digits. The device only listens for this while
// it's waiting to be provisioned.

// ErrOTAUnsupported means the device has no raw data characteristic, i.e.
// its firmware predates Bluetooth updates.
var ErrOTAUnsupported = errors.New("the device's firmware doesn't support Bluetooth updates")

// FirmwareInfo is the device's reply to {"t":"firmware"}.
type FirmwareInfo struct {
	Version string `json:"version"`
	Build   string `json:"build"`
	Target  string `json:"target"`
	SDK     string `json:"SDK"`
	Part    int    `json:"part"` // size of the running app partition, bytes
	App     int    `json:"app"`  // size of the running image, bytes
	MD5     string `json:"md5"`  // of the running image
}

type otaInfo struct {
	MaxChunk int    `json:"max_chunk"`
	MaxBlock int    `json:"max_block"`
	Offset   int    `json:"offset"` // set when an interrupted update can be resumed
	SHA256   string `json:"sha256"` // of the bytes received so far
}

const blockAttempts = 5

// SupportsOTA reports whether the device exposes the raw data
// characteristic Bluetooth updates are written to.
func (s *Session) SupportsOTA() bool { return s.writeRaw != nil }

// Firmware asks the device about its running image.
func (s *Session) Firmware(ctx context.Context) (*FirmwareInfo, error) {
	if err := s.send(map[string]string{"t": "firmware"}); err != nil {
		return nil, err
	}
	m, err := s.await(ctx, nil, "firmware")
	if err != nil {
		return nil, err
	}
	var fw FirmwareInfo
	if err := json.Unmarshal(m.raw, &fw); err != nil {
		return nil, fmt.Errorf("decode firmware: %w", err)
	}
	return &fw, nil
}

// Flash sends image to the device (heatshrink-compressed if compressed)
// and tells it to apply it; the device reboots into the new image once
// it's verified. If an earlier attempt with the same image was
// interrupted, it resumes where that one stopped. progress (if non-nil)
// is called with the bytes the device has accepted.
func (s *Session) Flash(ctx context.Context, image []byte, compressed bool, progress func(done, total int)) error {
	if !s.SupportsOTA() {
		return ErrOTAUnsupported
	}
	if len(image) == 0 {
		return errors.New("firmware image is empty")
	}
	// The device only looks at the name's extension, and a fixed name
	// keeps ota_start within one write at small MTUs.
	name := "firmware.bin"
	if compressed {
		name += ".hs"
	}
	sum := sha256.Sum256(image)
	digest := base64.StdEncoding.EncodeToString(sum[:])

	if err := s.send(map[string]string{"t": "ota_get_info"}); err != nil {
		return err
	}
	m, err := s.awaitWithin(ctx, 10*time.Second, "ota_info")
	if err != nil {
		return fmt.Errorf("ota_get_info: %w", err)
	}
	var info otaInfo
	if err := json.Unmarshal(m.raw, &info); err != nil {
		return fmt.Errorf("decode ota_info: %w", err)
	}
	if info.MaxChunk <= 0 || info.MaxBlock <= 0 {
		return fmt.Errorf("device reported unusable OTA limits: %s", m.raw)
	}

	// Resume only if what the device already holds is a prefix of this
	// image; otherwise ota_start at 0 makes it start over.
	offset := 0
	if info.Offset > 0 && info.Offset < len(image) {
		if prefix := sha256.Sum256(image[:info.Offset]); base64.StdEncoding.EncodeToString(prefix[:]) == info.SHA256 {
			offset = info.Offset
		}
	}
	start := func(offset int) error {
		msg := map[string]any{"t": "ota_start", "name": name, "sha256": digest, "offset": offset, "size": len(image)}
		if err := s.send(msg); err != nil {
			return err
		}
		// A fresh start erases the whole update partition before the
		// device replies. On an ESP32-C3 (2026-12-06) the link didn't
		// survive that, so a timeout here is usual on a first attempt:
		// the caller reconnects and the retry resumes at once.
		_, err := s.awaitWithin(ctx, 30*time.Second, "ota_start_ok")
		return err
	}
	err = start(offset)
	if err != nil && offset > 0 {
		// The prefix matched but the device's update is for a different
		// whole image (ota_info doesn't say which), so start over.
		offset = 0
		err = start(0)
	}
	if err != nil {
		return fmt.Errorf("ota_start: %w", err)
	}
	if progress != nil {
		progress(offset, len(image))
	}

	blockSize := info.MaxChunk * info.MaxBlock
	for offset < len(image) {
		block := image[offset:min(offset+blockSize, len(image))]
		if err := s.sendBlock(ctx, offset, block, info.MaxChunk); err != nil {
			return fmt.Errorf("at byte %d of %d: %w", offset, len(image), err)
		}
		offset += len(block)
		if progress != nil {
			progress(offset, len(image))
		}
	}

	if err := s.send(map[string]string{"t": "ota_finish"}); err != nil {
		return err
	}
	// The device checks the whole image's digest before answering.
	if _, err := s.awaitWithin(ctx, time.Minute, "ota_ok"); err != nil {
		return fmt.Errorf("ota_finish: %w", err)
	}
	return nil
}

// sendBlock writes one block as raw chunks and asks the device to apply
// it, resending it when the device reports a recoverable block failure.
func (s *Session) sendBlock(ctx context.Context, offset int, block []byte, chunk int) error {
	apply := map[string]any{"t": "ota_block_apply", "offset": offset, "crc": fmt.Sprintf("%08x", crc32.ChecksumIEEE(block))}
	var lastFail string
	for range blockAttempts {
		for i := 0; i < len(block); i += chunk {
			if err := s.writeRaw(block[i:min(i+chunk, len(block))]); err != nil {
				return fmt.Errorf("%w: write data: %v", errLinkLost, err)
			}
		}
		if err := s.send(apply); err != nil {
			return err
		}
		m, err := s.nextOf(ctx, 15*time.Second, "ota_block_ok", "ota_block_fail", "ota_fail")
		if err != nil {
			return fmt.Errorf("ota_block_apply: %w", err)
		}
		switch m.kind() {
		case "ota_block_ok":
			return nil
		case "ota_fail":
			return fmt.Errorf("device aborted the update: %s", m.msg())
		}
		lastFail = m.msg()
	}
	return fmt.Errorf("block rejected %d times (last: %s)", blockAttempts, lastFail)
}

// awaitWithin is await with its own deadline, so a device that silently
// ignores an unknown command doesn't hang the caller.
func (s *Session) awaitWithin(ctx context.Context, d time.Duration, want ...string) (message, error) {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	m, err := s.await(ctx, nil, want...)
	if err != nil && m.failed() {
		return m, fmt.Errorf("device replied %s", m.msg())
	}
	return m, err
}

// nextOf reads until one of want arrives, without await's treatment of
// *_fail as fatal (ota_block_fail is worth a resend).
func (s *Session) nextOf(ctx context.Context, d time.Duration, want ...string) (message, error) {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	for {
		m, err := s.next(ctx)
		if err != nil {
			return m, err
		}
		for _, w := range want {
			if m.kind() == w {
				return m, nil
			}
		}
	}
}

// msg is a failure reply's reason, e.g. `ota_fail: verification failed`.
func (m message) msg() string {
	if reason, ok := m.fields["msg"].(string); ok {
		return m.kind() + ": " + reason
	}
	return m.kind()
}
