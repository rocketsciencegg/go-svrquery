package a2s

import (
	"bytes"
	"compress/bzip2"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"math"
)

type serverKind uint8

const (
	serverKindUnknown serverKind = iota
	serverKindGoldSrc
	serverKindSource
	serverKindSourceLegacy
)

// packetReader reads little-endian primitives and NUL-terminated strings from a byte slice.
type packetReader struct {
	data []byte
	pos  int
}

// newPacketReader returns a [packetReader] positioned at the start of data.
func newPacketReader(data []byte) *packetReader {
	return &packetReader{data: data}
}

// remaining returns the number of unread bytes in the buffer.
func (r *packetReader) remaining() int {
	return len(r.data) - r.pos
}

// readByte reads a single byte from the buffer.
func (r *packetReader) readByte() (byte, error) {
	if r.remaining() < 1 {
		return 0, errPacketTooShort
	}
	b := r.data[r.pos]
	r.pos++
	return b, nil
}

// readUint16 reads a little-endian uint16 from the buffer.
func (r *packetReader) readUint16() (uint16, error) {
	if r.remaining() < 2 {
		return 0, errPacketTooShort
	}
	v := binary.LittleEndian.Uint16(r.data[r.pos:])
	r.pos += 2
	return v, nil
}

// readUint32 reads a little-endian uint32 from the buffer.
func (r *packetReader) readUint32() (uint32, error) {
	if r.remaining() < 4 {
		return 0, errPacketTooShort
	}
	v := binary.LittleEndian.Uint32(r.data[r.pos:])
	r.pos += 4
	return v, nil
}

// readInt32 reads a little-endian int32 from the buffer.
func (r *packetReader) readInt32() (int32, error) {
	v, err := r.readUint32()
	return int32(v), err
}

// readUint64 reads a little-endian uint64 from the buffer.
func (r *packetReader) readUint64() (uint64, error) {
	if r.remaining() < 8 {
		return 0, errPacketTooShort
	}
	v := binary.LittleEndian.Uint64(r.data[r.pos:])
	r.pos += 8
	return v, nil
}

// readFloat32 reads a little-endian IEEE 754 float32 from the buffer.
func (r *packetReader) readFloat32() (float32, error) {
	v, err := r.readUint32()
	if err != nil {
		return 0, err
	}
	return math.Float32frombits(v), nil
}

// readString reads a NUL-terminated string from the buffer.
func (r *packetReader) readString() (string, error) {
	idx := bytes.IndexByte(r.data[r.pos:], 0)
	if idx < 0 {
		return "", errPacketTooShort
	}

	s := string(r.data[r.pos : r.pos+idx])
	r.pos += idx + 1
	return s, nil
}

// splitStream tracks reassembly state for a single split-packet ID.
type splitStream struct {
	id           uint32
	kind         serverKind
	pending      [][]byte
	pendingBytes int
	fragments    [][]byte
	totalFrags   int
	received     int
	reads        int
	totalLen     int
	compressed   bool
}

// add decodes and stores raw into the stream, returning true once all fragments are present.
func (s *splitStream) add(raw []byte) (bool, error) {
	if s.kind == serverKindUnknown {
		s.kind = detectSplitKind(raw, s.id)
		if s.kind == serverKindUnknown {
			if len(s.pending) >= maxSplitPackets {
				return false, fmt.Errorf("%w: too many unclassified fragments", errSplitPacket)
			}
			if s.pendingBytes+len(raw) > maxDecompressedSize {
				return false, fmt.Errorf("%w: unclassified split payload exceeds limit %d",
					errSplitPacket, maxDecompressedSize)
			}
			s.pending = append(s.pending, bytes.Clone(raw))
			s.pendingBytes += len(raw)
			return false, nil
		}
		for _, p := range s.pending {
			if err := s.addDecoded(p, true); err != nil {
				return false, err
			}
		}
		s.pending = nil
		s.pendingBytes = 0
	}

	if err := s.addDecoded(raw, false); err != nil {
		return false, err
	}
	return s.fragments != nil && s.received == s.totalFrags, nil
}

// addDecoded parses a single fragment using the stream's resolved serverKind and records its payload.
// When owned is false, the fragment payload is cloned before retaining it because raw aliases the reused read buffer.
func (s *splitStream) addDecoded(raw []byte, owned bool) error {
	frag, err := parseSplitFragment(raw, s.kind)
	if err != nil {
		return err
	}
	if s.fragments == nil {
		s.totalFrags = frag.total
		s.compressed = frag.compressed
		s.fragments = make([][]byte, s.totalFrags)
	} else if frag.total != s.totalFrags {
		return fmt.Errorf("%w: mismatched fragment count %d (expected %d)",
			errSplitPacket, frag.total, s.totalFrags)
	}
	if s.fragments[frag.index] == nil {
		if s.totalLen+len(frag.payload) > maxDecompressedSize {
			return fmt.Errorf("%w: split payload exceeds limit %d", errSplitPacket, maxDecompressedSize)
		}
		payload := frag.payload
		if !owned {
			payload = bytes.Clone(payload)
		}
		s.fragments[frag.index] = payload
		s.received++
		s.totalLen += len(payload)
	}
	return nil
}

// assemble concatenates all received fragments, decompresses bzip2 payloads when
// flagged, verifies the inner 0xFFFFFFFF header, and returns the payload.
func (s *splitStream) assemble() ([]byte, error) {
	combined := make([]byte, 0, s.totalLen)
	for _, f := range s.fragments {
		combined = append(combined, f...)
	}

	if s.compressed {
		var err error
		combined, err = decompressSplitPayload(combined)
		if err != nil {
			return nil, err
		}
	}

	if len(combined) < 4 {
		return nil, fmt.Errorf("reassembled packet: %w", errPacketTooShort)
	}
	if hdr := binary.LittleEndian.Uint32(combined[:4]); hdr != headerSingleUint32 {
		return nil, fmt.Errorf("%w: reassembled header 0x%08x", errInvalidHeader, hdr)
	}
	return combined[4:], nil
}

type splitFragment struct {
	id         uint32
	total      int
	index      int
	compressed bool
	kind       serverKind
	payload    []byte
}

// parseSplitFragment decodes a single GoldSrc or Source split-packet fragment.
func parseSplitFragment(raw []byte, kind serverKind) (splitFragment, error) {
	if len(raw) < 9 {
		return splitFragment{}, fmt.Errorf("split packet header: %w", errPacketTooShort)
	}
	id := binary.LittleEndian.Uint32(raw[4:8])

	if kind == serverKindUnknown {
		kind = detectSplitKind(raw, id)
	}

	if kind == serverKindGoldSrc {
		pktByte := raw[8]
		total := int(pktByte & 0x0F)
		index := int(pktByte >> 4)
		if total == 0 || total > maxSplitPackets || index >= total {
			return splitFragment{}, fmt.Errorf("%w: invalid goldsrc split index %d/%d", errSplitPacket, index, total)
		}

		return splitFragment{
			id:      id,
			total:   total,
			index:   index,
			kind:    serverKindGoldSrc,
			payload: raw[9:],
		}, nil
	}

	// Source Engine split format: 4-byte header + 4-byte id + 1-byte total + 1-byte index,
	// plus an optional 2-byte split size omitted by older Source servers (AppIDs 215, 17550,
	// 17700, and 240 protocol 7):
	// https://developer.valvesoftware.com/wiki/Server_queries#Multi-packet_Response_Format
	hdrLen := 12
	if kind == serverKindSourceLegacy {
		hdrLen = 10
	} else {
		kind = serverKindSource
	}
	if len(raw) < hdrLen {
		return splitFragment{}, fmt.Errorf("source split packet header: %w", errPacketTooShort)
	}

	total := int(raw[8])
	index := int(raw[9])
	if total == 0 || total > maxSplitPackets || index >= total {
		return splitFragment{}, fmt.Errorf("%w: invalid source split index %d/%d", errSplitPacket, index, total)
	}

	return splitFragment{
		id:         id,
		total:      total,
		index:      index,
		compressed: id&compressedFlag != 0,
		kind:       kind,
		payload:    raw[hdrLen:],
	}, nil
}

// detectSplitKind infers GoldSrc (9-byte), legacy Source (10-byte), or Source (12-byte)
// split framing when unambiguously identifiable (e.g. fragment 0 carrying the inner
// 0xFFFFFFFF header or bzip2 "BZh" magic); otherwise it returns serverKindUnknown.
func detectSplitKind(raw []byte, id uint32) serverKind {
	switch {
	case len(raw) < 10:
		return serverKindGoldSrc
	// Check unambiguous fragment-0 signatures first: GoldSrc uses all 32 bits of the
	// packet ID (no compression flag), so its fragment 0 must be matched before testing
	// compressedFlag.
	case len(raw) >= 13 && (raw[8]>>4) == 0 && (raw[8]&0x0F) >= 2 && binary.LittleEndian.Uint32(raw[9:13]) == headerSingleUint32:
		return serverKindGoldSrc
	case len(raw) >= 16 && raw[9] == 0 && binary.LittleEndian.Uint32(raw[12:16]) == headerSingleUint32:
		return serverKindSource
	case len(raw) >= 14 && raw[9] == 0 && binary.LittleEndian.Uint32(raw[10:14]) == headerSingleUint32:
		return serverKindSourceLegacy
	}

	if id&compressedFlag != 0 && raw[9] == 0 && raw[8] > 0 {
		// Compressed Source fragment 0 carries uint32 size + uint32 crc32 + "BZh"
		// immediately after the 10-byte (legacy) or 12-byte (standard) split header.
		if len(raw) >= 21 && bytes.Equal(raw[18:21], []byte("BZh")) {
			return serverKindSourceLegacy
		}
		if len(raw) >= 23 && bytes.Equal(raw[20:23], []byte("BZh")) {
			return serverKindSource
		}
		if raw[8] == 1 {
			return serverKindSource
		}
	}

	return serverKindUnknown
}

// decompressSplitPayload decompresses a bzip2-compressed Source split payload and validates its size and CRC32.
func decompressSplitPayload(combined []byte) ([]byte, error) {
	if len(combined) < 8 {
		return nil, fmt.Errorf("%w: compressed header too short", errDecompression)
	}

	decompressedSize := binary.LittleEndian.Uint32(combined[0:4])
	expectedCRC := binary.LittleEndian.Uint32(combined[4:8])

	if decompressedSize > maxDecompressedSize {
		return nil, fmt.Errorf("%w: decompressed size %d exceeds limit %d",
			errDecompression, decompressedSize, maxDecompressedSize,
		)
	}

	zr := bzip2.NewReader(bytes.NewReader(combined[8:]))
	out, err := io.ReadAll(io.LimitReader(zr, int64(decompressedSize)+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errDecompression, err)
	}

	if uint64(len(out)) != uint64(decompressedSize) {
		return nil, fmt.Errorf("%w: size mismatch: got %d, expected %d",
			errDecompression, len(out), decompressedSize,
		)
	}

	if gotCRC := crc32.ChecksumIEEE(out); gotCRC != expectedCRC {
		return nil, fmt.Errorf("%w: crc32 mismatch: got 0x%08x, expected 0x%08x",
			errDecompression, gotCRC, expectedCRC,
		)
	}

	return out, nil
}
