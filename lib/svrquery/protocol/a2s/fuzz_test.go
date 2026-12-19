package a2s

import (
	"embed"
	"encoding/binary"
	"fmt"
	"io"
	"testing"

	"github.com/multiplay/go-svrquery/lib/svrquery/clienttest"
	"github.com/stretchr/testify/require"
)

//go:embed testdata/*
var testdataFS embed.FS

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
	f.Add(clienttest.LoadData(f, testdataFS, "source_tf2_info")[4:])
	f.Add(clienttest.LoadData(f, testdataFS, "source_the_ship_info")[4:])
	f.Add(clienttest.LoadData(f, testdataFS, "goldsrc_steam_info")[4:])
	f.Add(clienttest.LoadData(f, testdataFS, "goldsrc_legacy_info_6d")[4:])
	f.Add(clienttest.LoadData(f, testdataFS, "goldsrc_legacy_info_49")[4:])
	f.Add([]byte{})
	f.Add([]byte{byte(ResponseTypeSource)})
	f.Add([]byte{byte(ResponseTypeGoldSrc)})

	f.Fuzz(func(t *testing.T, payload []byte) {
		var q Queryer
		info, err := q.parseInfo(payload)
		if err != nil {
			require.Nil(t, info)
			return
		}
		require.NotNil(t, info)
		require.True(t, info.Is(ResponseTypeSource) || info.Is(ResponseTypeGoldSrc), "unexpected response type: 0x%02x", info.ResponseType)
		require.GreaterOrEqual(t, info.NumClients(), int64(0))
		require.GreaterOrEqual(t, info.MaxClients(), int64(0))
	})
}

func FuzzParsePlayers(f *testing.F) {
	f.Add(clienttest.LoadData(f, testdataFS, "source_tf2_players")[4:])
	f.Add(clienttest.LoadData(f, testdataFS, "source_the_ship_players")[4:])
	f.Add([]byte{responsePlayer, 0})
	f.Add([]byte{responsePlayer, 255})

	f.Fuzz(func(t *testing.T, payload []byte) {
		var q Queryer
		players, err := q.parsePlayers(payload)
		if err != nil {
			require.Nil(t, players)
		}
		shipQ := Queryer{appID: theShipAppID}
		shipPlayers, err := shipQ.parsePlayers(payload)
		if err != nil {
			require.Nil(t, shipPlayers)
		}
	})
}

func FuzzParseRules(f *testing.F) {
	f.Add([]byte{responseRules, 0, 0})
	f.Add([]byte{responseRules, 1, 0, 'k', 0, 'v', 0})
	f.Add([]byte{responseRules, 0xFF, 0xFF})

	f.Fuzz(func(t *testing.T, payload []byte) {
		rules, err := parseRules(payload)
		if err != nil {
			require.Nil(t, rules)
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
			require.Nil(t, out)
			return
		}
		require.LessOrEqual(t, len(out), maxDecompressedSize)
	})
}

func FuzzReadSplitPacket(f *testing.F) {
	tf2Frags := make([][]byte, 5)
	for i := range 5 {
		tf2Frags[i] = clienttest.LoadData(f, testdataFS, fmt.Sprintf("source_tf2_rules_%d", i))
	}
	gsFrags := make([][]byte, 2)
	for i := range 2 {
		gsFrags[i] = clienttest.LoadData(f, testdataFS, fmt.Sprintf("goldsrc_steam_rules_%d", i))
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
		q := newQueryer(nil)(sc).(*Queryer)
		q.kind = serverKind(rawKind % 4)

		payload, err := q.readPacket()
		if err != nil {
			require.Nil(t, payload)
		}
	})
}
