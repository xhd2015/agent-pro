package sessionformat

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/klauspost/compress/zstd"
)

// ZstdMagic is the Zstandard frame magic number.
const ZstdMagic uint32 = 0xFD2FB528

// ErrTornTail reports a final plaintext fragment without its newline, or a
// final Zstandard frame that never completed. Such a fragment belongs to an
// append that never resolved and is not part of the log.
var ErrTornTail = errors.New("session: torn tail")

// FrameRange is one structurally complete Zstandard frame in byte offsets.
type FrameRange struct {
	Start, End int
}

// ZstdFrames locates complete concatenated frames. A torn final frame returns
// tornStart >= 0 with only the complete prefix.
func ZstdFrames(buf []byte) (frames []FrameRange, tornStart int, err error) {
	offset := 0
	for offset < len(buf) {
		start := offset
		if len(buf)-offset < 4 {
			return frames, start, nil
		}
		magic := uint32(buf[offset]) | uint32(buf[offset+1])<<8 | uint32(buf[offset+2])<<16 | uint32(buf[offset+3])<<24
		if magic != ZstdMagic {
			return nil, 0, fmt.Errorf("corrupt Zstandard session log: invalid frame magic at byte %d", offset)
		}
		offset += 4
		if offset == len(buf) {
			return frames, start, nil
		}
		descriptor := buf[offset]
		offset++
		if descriptor&0x18 != 0 {
			return nil, 0, fmt.Errorf("corrupt Zstandard session log: reserved frame-header bit at byte %d", offset-1)
		}
		contentSizeFlag := descriptor >> 6
		singleSegment := descriptor&0x20 != 0
		checksum := descriptor&0x04 != 0
		dictionaryFlag := descriptor & 0x03
		dictionaryBytes := int(dictionaryFlag)
		if dictionaryFlag == 3 {
			dictionaryBytes = 4
		}
		contentSizeBytes := 0
		if contentSizeFlag == 0 {
			if singleSegment {
				contentSizeBytes = 1
			}
		} else {
			contentSizeBytes = 1 << contentSizeFlag
		}
		remainingHeader := dictionaryBytes + contentSizeBytes
		if !singleSegment {
			remainingHeader++
		}
		if len(buf)-offset < remainingHeader {
			return frames, start, nil
		}
		offset += remainingHeader
		for {
			if len(buf)-offset < 3 {
				return frames, start, nil
			}
			blockHeader := uint32(buf[offset]) | uint32(buf[offset+1])<<8 | uint32(buf[offset+2])<<16
			offset += 3
			lastBlock := blockHeader&1 != 0
			blockType := (blockHeader >> 1) & 0x03
			blockSize := int(blockHeader >> 3)
			if blockType == 0x03 {
				return nil, 0, fmt.Errorf("corrupt Zstandard session log: reserved block type at byte %d", offset-3)
			}
			payloadBytes := blockSize
			if blockType == 0x01 {
				payloadBytes = 1
			}
			if len(buf)-offset < payloadBytes {
				return frames, start, nil
			}
			offset += payloadBytes
			if lastBlock {
				break
			}
		}
		if checksum {
			if len(buf)-offset < 4 {
				return frames, start, nil
			}
			offset += 4
		}
		frames = append(frames, FrameRange{Start: start, End: offset})
	}
	return frames, -1, nil
}

// FrameEncoder writes one independently decodable, checksummed frame per call,
// matching the DeepSeek Harness container framing.
type FrameEncoder struct {
	enc *zstd.Encoder
}

// NewFrameEncoder builds a frame encoder with the DSH encoder options, so a
// re-encoded log stays byte-identical to one the store writes.
func NewFrameEncoder() (*FrameEncoder, error) {
	enc, err := zstd.NewWriter(nil,
		zstd.WithEncoderConcurrency(1),
		zstd.WithEncoderCRC(true),
		zstd.WithZeroFrames(true),
		zstd.WithSingleSegment(false),
	)
	if err != nil {
		return nil, fmt.Errorf("session: zstd encoder: %w", err)
	}
	return &FrameEncoder{enc: enc}, nil
}

// CompressFrame encodes one complete frame.
func (e *FrameEncoder) CompressFrame(plain []byte) []byte {
	return e.enc.EncodeAll(plain, nil)
}

// Close frees encoder resources.
func (e *FrameEncoder) Close() {
	if e != nil && e.enc != nil {
		e.enc.Close()
	}
}

// FrameDecoder decodes complete frames in source order.
type FrameDecoder struct {
	dec *zstd.Decoder
}

// NewFrameDecoder builds a frame decoder.
func NewFrameDecoder() (*FrameDecoder, error) {
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, fmt.Errorf("session: zstd decoder: %w", err)
	}
	return &FrameDecoder{dec: dec}, nil
}

// DecompressFrame decodes one complete frame and validates its checksum.
func (d *FrameDecoder) DecompressFrame(frame []byte) ([]byte, error) {
	out, err := d.dec.DecodeAll(frame, nil)
	if err != nil {
		return nil, fmt.Errorf("session: corrupt Zstandard frame: %w", err)
	}
	return out, nil
}

// Close frees decoder resources.
func (d *FrameDecoder) Close() {
	if d != nil && d.dec != nil {
		d.dec.Close()
	}
}

// DecodeLog reads a whole artifact, returning the committed plaintext prefix.
// A structurally complete log decodes byte-for-byte; a torn tail is dropped.
// encoding is "zstd" (the DSH default) or "none" (plain JSONL).
func DecodeLog(raw []byte, encoding string) ([]byte, error) {
	if encoding == "none" {
		committed := bytes.LastIndexByte(raw, '\n')
		if committed < 0 {
			return nil, ErrTornTail
		}
		return raw[:committed+1], nil
	}
	frames, _, err := ZstdFrames(raw)
	if err != nil {
		return nil, err
	}
	decoder, err := NewFrameDecoder()
	if err != nil {
		return nil, err
	}
	defer decoder.Close()
	var out bytes.Buffer
	for _, frame := range frames {
		plain, err := decoder.DecompressFrame(raw[frame.Start:frame.End])
		if err != nil {
			return nil, err
		}
		out.Write(plain)
	}
	return out.Bytes(), nil
}

// EncodeLogLines encodes a rewritten log: the header line alone in the first
// zstd frame and later frames carrying cut batches of at most 256 KiB plaintext,
// or plain jsonl lines. encoding is "zstd" or "none".
func EncodeLogLines(headerLine []byte, eventLines [][]byte, encoding string) ([]byte, error) {
	if encoding != "zstd" && encoding != "none" {
		return nil, fmt.Errorf("session: unsupported encoding %q", encoding)
	}
	var out bytes.Buffer
	if encoding == "zstd" {
		encoder, err := NewFrameEncoder()
		if err != nil {
			return nil, err
		}
		defer encoder.Close()
		// Header alone in the first frame, matching the store's own layout.
		out.Write(encoder.CompressFrame(append(append([]byte(nil), headerLine...), '\n')))
		const maxFramePlain = 256 << 10
		var batch bytes.Buffer
		flush := func() {
			if batch.Len() == 0 {
				return
			}
			out.Write(encoder.CompressFrame(batch.Bytes()))
			batch.Reset()
		}
		for _, line := range eventLines {
			batch.Write(line)
			batch.WriteByte('\n')
			if batch.Len() >= maxFramePlain {
				flush()
			}
		}
		flush()
		return out.Bytes(), nil
	}
	out.Write(headerLine)
	out.WriteByte('\n')
	for _, line := range eventLines {
		out.Write(line)
		out.WriteByte('\n')
	}
	return out.Bytes(), nil
}
