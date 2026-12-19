package a2s

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// loadFuzzSeed reads a recorded wire fixture from testdata for seeding a fuzz target.
func loadFuzzSeed(f *testing.F, name string) []byte {
	f.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		f.Fatalf("read seed %s: %v", name, err)
	}
	return b
}

// packDatagrams encodes a slice of UDP datagrams as uint16 length-prefixed records for fuzzing.
func packDatagrams(pkts ...[]byte) []byte {
	var out []byte
	for _, p := range pkts {
		if len(p) > 0xFFFF {
			continue
		}
		out = binary.LittleEndian.AppendUint16(out, uint16(len(p)))
		out = append(out, p...)
	}
	return out
}

// unpackDatagrams decodes uint16 length-prefixed records into discrete UDP datagrams.
func unpackDatagrams(data []byte) [][]byte {
	var pkts [][]byte
	for len(data) >= 2 && len(pkts) < maxSplitPackets+8 {
		n := int(binary.LittleEndian.Uint16(data[:2]))
		data = data[2:]
		if n > len(data) {
			n = len(data)
		}
		pkts = append(pkts, data[:n])
		data = data[n:]
	}
	return pkts
}

// sliceClient is an in-memory [protocol.Client] that replays a slice of datagrams for fuzzing.
type sliceClient struct {
	pkts [][]byte
	pos  int
}

// Read copies the next datagram into p or returns [io.EOF] when exhausted.
func (c *sliceClient) Read(p []byte) (int, error) {
	if c.pos >= len(c.pkts) {
		return 0, io.EOF
	}
	n := copy(p, c.pkts[c.pos])
	c.pos++
	return n, nil
}

// Write discards outbound bytes during read-path fuzzing.
func (c *sliceClient) Write(p []byte) (int, error) {
	return len(p), nil
}

// Close implements [io.Closer].
func (c *sliceClient) Close() error {
	return nil
}

// Key implements [protocol.Client].
func (c *sliceClient) Key() string {
	return ""
}

// Address implements [protocol.Client].
func (c *sliceClient) Address() string {
	return "127.0.0.1:27015"
}

func FuzzParseInfo(f *testing.F) {
	f.Add(loadFuzzSeed(f, "source_tf2_info")[4:])
	f.Add(loadFuzzSeed(f, "goldsrc_steam_info")[4:])
	f.Add(loadFuzzSeed(f, "goldsrc_legacy_info_6d")[4:])
	f.Add(loadFuzzSeed(f, "goldsrc_legacy_info_49")[4:])
	f.Add([]byte{})
	f.Add([]byte{byte(ResponseTypeSource)})
	f.Add([]byte{byte(ResponseTypeGoldSrc)})

	f.Fuzz(func(t *testing.T, payload []byte) {
		info, err := ParseInfo(payload)
		if err != nil {
			if info != nil {
				t.Fatalf("expected nil info on error %v, got %#v", err, info)
			}
			return
		}
		if info == nil {
			t.Fatal("expected non-nil info on nil error")
		}
		if !info.Is(ResponseTypeSource) && !info.Is(ResponseTypeGoldSrc) {
			t.Fatalf("unexpected response type: 0x%02x", info.ResponseType)
		}
		if info.NumClients() < 0 || info.MaxClients() < 0 {
			t.Fatalf("negative player counts: %d/%d", info.NumClients(), info.MaxClients())
		}
	})
}

func FuzzParsePlayers(f *testing.F) {
	f.Add(loadFuzzSeed(f, "source_tf2_players")[4:])
	f.Add([]byte{responsePlayer, 0})
	f.Add([]byte{responsePlayer, 255})

	f.Fuzz(func(t *testing.T, payload []byte) {
		players, err := ParsePlayers(payload)
		if err != nil && players != nil {
			t.Fatalf("expected nil players on error %v, got %d entries", err, len(players))
		}
	})
}

func FuzzParseRules(f *testing.F) {
	f.Add([]byte{responseRules, 0, 0})
	f.Add([]byte{responseRules, 1, 0, 'k', 0, 'v', 0})
	f.Add([]byte{responseRules, 0xFF, 0xFF})

	f.Fuzz(func(t *testing.T, payload []byte) {
		rules, err := ParseRules(payload)
		if err != nil && rules != nil {
			t.Fatalf("expected nil rules on error %v, got %d entries", err, len(rules))
		}
	})
}

func FuzzDecompressSplitPayload(f *testing.F) {
	f.Add([]byte{})
	f.Add([]byte{0, 0, 0, 0, 0, 0, 0, 0})
	f.Add([]byte{0xFF, 0xFF, 0xFF, 0xFF, 0, 0, 0, 0, 'B', 'Z', 'h'})

	f.Fuzz(func(t *testing.T, combined []byte) {
		out, err := decompressSplitPayload(combined)
		if err != nil {
			if out != nil {
				t.Fatalf("expected nil output on error %v", err)
			}
			return
		}
		if len(out) > maxDecompressedSize {
			t.Fatalf("decompressed size %d exceeds limit %d", len(out), maxDecompressedSize)
		}
	})
}

func FuzzReadSplitPacket(f *testing.F) {
	tf2Frags := make([][]byte, 5)
	for i := range 5 {
		tf2Frags[i] = loadFuzzSeed(f, fmt.Sprintf("source_tf2_rules_%d", i))
	}
	gsFrags := make([][]byte, 2)
	for i := range 2 {
		gsFrags[i] = loadFuzzSeed(f, fmt.Sprintf("goldsrc_steam_rules_%d", i))
	}

	f.Add(uint8(serverKindSource), packDatagrams(tf2Frags...))
	f.Add(uint8(serverKindUnknown), packDatagrams(tf2Frags[4], tf2Frags[2], tf2Frags[0], tf2Frags[3], tf2Frags[1]))
	f.Add(uint8(serverKindGoldSrc), packDatagrams(gsFrags...))
	f.Add(uint8(serverKindUnknown), packDatagrams(gsFrags[1], gsFrags[0]))

	f.Fuzz(func(t *testing.T, rawKind uint8, data []byte) {
		pkts := unpackDatagrams(data)
		if len(pkts) == 0 {
			return
		}
		sc := &sliceClient{pkts: pkts}
		q := newQueryer(sc).(*Queryer)
		q.kind = serverKind(rawKind % 3)

		payload, err := q.readPacket()
		if err != nil && payload != nil {
			t.Fatalf("expected nil payload on error %v", err)
		}
	})
}
