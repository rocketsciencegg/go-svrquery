package a2s

import (
	"bytes"
	"compress/bzip2"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"strconv"
	"strings"
)

type serverKind uint8

const (
	serverKindUnknown serverKind = iota
	serverKindGoldSrc
	serverKindSource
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

// ParseInfo parses an A2S_INFO response payload (starting at the response type byte,
// after the 4-byte 0xFFFFFFFF framing header).
func ParseInfo(payload []byte) (*Info, error) {
	r := newPacketReader(payload)
	respType, err := r.readByte()
	if err != nil {
		return nil, fmt.Errorf("read response type: %w", err)
	}

	switch ResponseType(respType) {
	case ResponseTypeSource:
		return parseSourceInfo(r)
	case ResponseTypeGoldSrc:
		return parseGoldSrcInfo(r)
	default:
		return nil, fmt.Errorf("%w: expected 0x%02x or 0x%02x, got 0x%02x",
			errUnexpectedResponse, ResponseTypeSource, ResponseTypeGoldSrc, respType,
		)
	}
}

// parseSourceInfo parses the body of a Source Engine (0x49) A2S_INFO response.
func parseSourceInfo(r *packetReader) (*Info, error) {
	info := &Info{
		ResponseType: ResponseTypeSource,
	}

	var err error
	if info.Protocol, err = r.readByte(); err != nil {
		return nil, fmt.Errorf("read protocol: %w", err)
	}

	if info.Name, err = r.readString(); err != nil {
		return nil, fmt.Errorf("read server name: %w", err)
	}

	if info.MapName, err = r.readString(); err != nil {
		return nil, fmt.Errorf("read map name: %w", err)
	}

	if info.Folder, err = r.readString(); err != nil {
		return nil, fmt.Errorf("read folder: %w", err)
	}

	if info.Game, err = r.readString(); err != nil {
		return nil, fmt.Errorf("read game: %w", err)
	}

	if info.AppID, err = r.readUint16(); err != nil {
		return nil, fmt.Errorf("read app id: %w", err)
	}

	players, err := r.readByte()
	if err != nil {
		return nil, fmt.Errorf("read players: %w", err)
	}

	info.Players = int64(players)

	maxPlayers, err := r.readByte()
	if err != nil {
		return nil, fmt.Errorf("read max players: %w", err)
	}

	info.MaxPlayers = int64(maxPlayers)

	if info.Bots, err = r.readByte(); err != nil {
		return nil, fmt.Errorf("read bots: %w", err)
	}

	srvType, err := r.readByte()
	if err != nil {
		return nil, fmt.Errorf("read server type: %w", err)
	}

	info.ServerType = ServerType(srvType)

	env, err := r.readByte()
	if err != nil {
		return nil, fmt.Errorf("read environment: %w", err)
	}

	info.Environment = Environment(env)

	vis, err := r.readByte()
	if err != nil {
		return nil, fmt.Errorf("read visibility: %w", err)
	}

	info.Visibility = vis != 0

	vac, err := r.readByte()
	if err != nil {
		return nil, fmt.Errorf("read vac: %w", err)
	}

	info.VAC = vac != 0

	if info.Version, err = r.readString(); err != nil {
		return nil, fmt.Errorf("read version: %w", err)
	}

	// Extra Data Flag (EDF) is optional.
	if r.remaining() >= 1 {
		if err := parseEDF(r, info); err != nil {
			return nil, err
		}
	}

	return info, nil
}

// parseEDF parses optional Extra Data Flag (EDF) fields into info.
func parseEDF(r *packetReader, info *Info) error {
	rawEDF, err := r.readByte()
	if err != nil {
		return fmt.Errorf("read edf: %w", err)
	}
	edf := EDF(rawEDF)
	info.EDF = edf

	// Wire order per Valve spec & qstat: Port (0x80), SteamID (0x10), SourceTV (0x40), Keywords (0x20), GameID (0x01).
	if edf&EDFPort != 0 {
		if info.Port, err = r.readUint16(); err != nil {
			return fmt.Errorf("read edf port: %w", err)
		}
	}

	if edf&EDFSteamID != 0 {
		if info.SteamID, err = r.readUint64(); err != nil {
			return fmt.Errorf("read edf steam id: %w", err)
		}
	}

	if edf&EDFSourceTV != 0 {
		if info.SourceTVPort, err = r.readUint16(); err != nil {
			return fmt.Errorf("read edf sourcetv port: %w", err)
		}
		if info.SourceTVName, err = r.readString(); err != nil {
			return fmt.Errorf("read edf sourcetv name: %w", err)
		}
	}

	if edf&EDFKeywords != 0 {
		if info.Keywords, err = r.readString(); err != nil {
			return fmt.Errorf("read edf keywords: %w", err)
		}
		applyRustKeywordOverrides(info)
	}

	if edf&EDFGameID != 0 {
		if info.GameID, err = r.readUint64(); err != nil {
			return fmt.Errorf("read edf game id: %w", err)
		}
	}

	return nil
}

// applyRustKeywordOverrides matches qstat's handling of Rust servers that encode
// player counts >255 in comma-separated EDF keywords (cp<N> and mp<N>).
func applyRustKeywordOverrides(info *Info) {
	if !strings.HasPrefix(info.Keywords, "rust") {
		return
	}

	for tag := range strings.SplitSeq(info.Keywords, ",") {
		if val, ok := strings.CutPrefix(tag, "cp"); ok {
			if n, err := strconv.ParseInt(val, 10, 64); err == nil && n >= 0 {
				info.Players = n
			}
		} else if val, ok := strings.CutPrefix(tag, "mp"); ok {
			if n, err := strconv.ParseInt(val, 10, 64); err == nil && n >= 0 {
				info.MaxPlayers = n
			}
		}
	}
}

// parseGoldSrcInfo parses the body of an obsolete GoldSrc (0x6D) A2S_INFO response.
func parseGoldSrcInfo(r *packetReader) (*Info, error) {
	info := &Info{
		ResponseType: ResponseTypeGoldSrc,
	}

	var err error
	if info.Address, err = r.readString(); err != nil {
		return nil, fmt.Errorf("read goldsrc address: %w", err)
	}
	if info.Name, err = r.readString(); err != nil {
		return nil, fmt.Errorf("read goldsrc server name: %w", err)
	}
	if info.MapName, err = r.readString(); err != nil {
		return nil, fmt.Errorf("read goldsrc map name: %w", err)
	}
	if info.Folder, err = r.readString(); err != nil {
		return nil, fmt.Errorf("read goldsrc folder: %w", err)
	}
	if info.Game, err = r.readString(); err != nil {
		return nil, fmt.Errorf("read goldsrc game: %w", err)
	}

	players, err := r.readByte()
	if err != nil {
		return nil, fmt.Errorf("read goldsrc players: %w", err)
	}

	info.Players = int64(players)

	maxPlayers, err := r.readByte()
	if err != nil {
		return nil, fmt.Errorf("read goldsrc max players: %w", err)
	}

	info.MaxPlayers = int64(maxPlayers)

	if info.Protocol, err = r.readByte(); err != nil {
		return nil, fmt.Errorf("read goldsrc protocol: %w", err)
	}

	srvType, err := r.readByte()
	if err != nil {
		return nil, fmt.Errorf("read goldsrc server type: %w", err)
	}

	info.ServerType = ServerType(srvType)

	env, err := r.readByte()
	if err != nil {
		return nil, fmt.Errorf("read goldsrc environment: %w", err)
	}

	info.Environment = Environment(env)

	vis, err := r.readByte()
	if err != nil {
		return nil, fmt.Errorf("read goldsrc visibility: %w", err)
	}

	info.Visibility = vis != 0

	modFlag, err := r.readByte()
	if err != nil {
		return nil, fmt.Errorf("read goldsrc mod flag: %w", err)
	}

	info.Mod = modFlag != 0

	if info.Mod {
		mod := &ModInfo{}
		if mod.Link, err = r.readString(); err != nil {
			return nil, fmt.Errorf("read goldsrc mod link: %w", err)
		}

		if mod.DownloadLink, err = r.readString(); err != nil {
			return nil, fmt.Errorf("read goldsrc mod download link: %w", err)
		}

		// Valve GoldSrc spec includes a NUL separator byte between DownloadLink and Version.
		if _, err = r.readString(); err != nil {
			return nil, fmt.Errorf("read goldsrc mod separator: %w", err)
		}

		if mod.Version, err = r.readUint32(); err != nil {
			return nil, fmt.Errorf("read goldsrc mod version: %w", err)
		}

		if mod.Size, err = r.readUint32(); err != nil {
			return nil, fmt.Errorf("read goldsrc mod size: %w", err)
		}

		svOnly, err := r.readByte()
		if err != nil {
			return nil, fmt.Errorf("read goldsrc mod server only: %w", err)
		}

		mod.ServerOnly = svOnly != 0

		clDLL, err := r.readByte()
		if err != nil {
			return nil, fmt.Errorf("read goldsrc mod custom dll: %w", err)
		}

		mod.CustomDLL = clDLL != 0
		info.ModInfo = mod
	}

	vac, err := r.readByte()
	if err != nil {
		return nil, fmt.Errorf("read goldsrc vac: %w", err)
	}

	info.VAC = vac != 0

	if info.Bots, err = r.readByte(); err != nil {
		return nil, fmt.Errorf("read goldsrc bots: %w", err)
	}

	return info, nil
}

// ParsePlayers parses an A2S_PLAYER (0x44) response payload (starting at the response type byte).
// It rejects truncated or overstated player lists strictly, returning nil and an error rather than partial entries.
func ParsePlayers(payload []byte) ([]Player, error) {
	r := newPacketReader(payload)
	respType, err := r.readByte()
	if err != nil {
		return nil, fmt.Errorf("read response type: %w", err)
	}

	if respType != responsePlayer {
		return nil, fmt.Errorf("%w: expected 0x%02x, got 0x%02x",
			errUnexpectedResponse, responsePlayer, respType)
	}

	count, err := r.readByte()
	if err != nil {
		return nil, fmt.Errorf("read player count: %w", err)
	}

	players := make([]Player, 0, min(int(count), r.remaining()/10))
	for range count {
		if r.remaining() == 0 {
			return nil, fmt.Errorf("truncated player list: %w", errPacketTooShort)
		}

		var p Player
		if p.Index, err = r.readByte(); err != nil {
			return nil, fmt.Errorf("read player index: %w", err)
		}

		if p.Name, err = r.readString(); err != nil {
			return nil, fmt.Errorf("read player name: %w", err)
		}

		if p.Score, err = r.readInt32(); err != nil {
			return nil, fmt.Errorf("read player score: %w", err)
		}

		if p.Duration, err = r.readFloat32(); err != nil {
			return nil, fmt.Errorf("read player duration: %w", err)
		}
		players = append(players, p)
	}

	return players, nil
}

// ParseRules parses an A2S_RULES (0x45) response payload (starting at the response type byte).
// It rejects truncated or overstated rule lists strictly, returning nil and an error rather than partial entries.
func ParseRules(payload []byte) ([]Rule, error) {
	r := newPacketReader(payload)
	respType, err := r.readByte()
	if err != nil {
		return nil, fmt.Errorf("read response type: %w", err)
	}

	if respType != responseRules {
		return nil, fmt.Errorf("%w: expected 0x%02x, got 0x%02x",
			errUnexpectedResponse, responseRules, respType,
		)
	}

	count, err := r.readUint16()
	if err != nil {
		return nil, fmt.Errorf("read rule count: %w", err)
	}

	rules := make([]Rule, 0, min(int(count), r.remaining()/2))
	for range count {
		if r.remaining() == 0 {
			return nil, fmt.Errorf("truncated rules list: %w", errPacketTooShort)
		}

		var rule Rule
		if rule.Name, err = r.readString(); err != nil {
			return nil, fmt.Errorf("read rule name: %w", err)
		}

		if rule.Value, err = r.readString(); err != nil {
			return nil, fmt.Errorf("read rule value: %w", err)
		}

		rules = append(rules, rule)
	}

	return rules, nil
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
			payload: bytes.Clone(raw[9:]),
		}, nil
	}

	// Source Engine (HL2) split format: 4-byte header + 4-byte id + 1-byte total + 1-byte index + 2-byte split size.
	if len(raw) < 12 {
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
		kind:       serverKindSource,
		payload:    bytes.Clone(raw[12:]),
	}, nil
}

// detectSplitKind infers GoldSrc (9-byte) vs Source (12-byte) split framing when
// unambiguously identifiable (e.g. compressed flag or fragment 0 carrying the inner
// 0xFFFFFFFF header); otherwise it returns serverKindUnknown.
func detectSplitKind(raw []byte, id uint32) serverKind {
	switch {
	case id&compressedFlag != 0:
		return serverKindSource
	case len(raw) < 12:
		return serverKindGoldSrc
	// Packet 0 carries the inner 0xFFFFFFFF header immediately after the split header.
	case len(raw) >= 16 && raw[9] == 0 && binary.LittleEndian.Uint32(raw[12:16]) == headerSingleUint32:
		return serverKindSource
	case len(raw) >= 13 && (raw[8]>>4) == 0 && (raw[8]&0x0F) >= 2 && binary.LittleEndian.Uint32(raw[9:13]) == headerSingleUint32:
		return serverKindGoldSrc
	default:
		return serverKindUnknown
	}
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
