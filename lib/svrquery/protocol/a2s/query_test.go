package a2s_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/multiplay/go-svrquery/lib/svrquery"
	"github.com/multiplay/go-svrquery/lib/svrquery/protocol"
	"github.com/multiplay/go-svrquery/lib/svrquery/protocol/a2s"
	"github.com/stretchr/testify/require"
)

const (
	wireRequestInfo       byte = 0x54
	wireRequestPlayer     byte = 0x55
	wireRequestRules      byte = 0x56
	wireResponseChallenge byte = 0x41
	wireResponsePlayer    byte = 0x44
	wireResponseRules     byte = 0x45
)

// appendCString appends s followed by a NUL terminator to b.
func appendCString(b []byte, s string) []byte {
	b = append(b, s...)
	return append(b, 0)
}

// startMockUDPServer starts a loopback UDP server that invokes handler for each received datagram.
func startMockUDPServer(t *testing.T, handler func(conn *net.UDPConn, addr *net.UDPAddr, req []byte) error) string {
	t.Helper()

	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	require.NoError(t, err)

	var (
		wg         sync.WaitGroup
		mu         sync.Mutex
		handlerErr error
	)
	wg.Go(func() {
		buf := make([]byte, 4096)
		for {
			n, addr, err := conn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if err := handler(conn, addr, buf[:n]); err != nil {
				mu.Lock()
				if handlerErr == nil {
					handlerErr = err
				}
				mu.Unlock()
			}
		}
	})

	t.Cleanup(func() {
		require.NoError(t, conn.Close())
		wg.Wait()
		require.NoError(t, handlerErr)
	})

	return conn.LocalAddr().String()
}

// frameSingle prepends the 4-byte single-packet header (0xFFFFFFFF) to payload.
func frameSingle(payload []byte) []byte {
	out := make([]byte, 0, 4+len(payload))
	out = binary.LittleEndian.AppendUint32(out, 0xFFFFFFFF)
	return append(out, payload...)
}

// makeSourceInfoPacket builds a framed Source Engine (0x49) A2S_INFO response packet from info.
func makeSourceInfoPacket(info *a2s.Info) []byte {
	var b []byte
	b = append(b, byte(a2s.ResponseTypeSource), info.Protocol)
	b = appendCString(b, info.Name)
	b = appendCString(b, info.MapName)
	b = appendCString(b, info.Folder)
	b = appendCString(b, info.Game)
	b = binary.LittleEndian.AppendUint16(b, info.AppID)
	b = append(b, byte(info.Players), byte(info.MaxPlayers), info.Bots, byte(info.ServerType), byte(info.Environment))
	if info.Visibility {
		b = append(b, 1)
	} else {
		b = append(b, 0)
	}
	if info.VAC {
		b = append(b, 1)
	} else {
		b = append(b, 0)
	}
	b = appendCString(b, info.Version)
	if info.EDF != 0 {
		b = append(b, byte(info.EDF))
		if info.HasEDF(a2s.EDFPort) {
			b = binary.LittleEndian.AppendUint16(b, info.Port)
		}
		if info.HasEDF(a2s.EDFKeywords) {
			b = appendCString(b, info.Keywords)
		}
	}
	return frameSingle(b)
}

// makeGoldSrcInfoPacket builds a framed GoldSrc (0x6D) A2S_INFO response packet from info.
func makeGoldSrcInfoPacket(info *a2s.Info) []byte {
	var b []byte
	b = append(b, byte(a2s.ResponseTypeGoldSrc))
	b = appendCString(b, info.Address)
	b = appendCString(b, info.Name)
	b = appendCString(b, info.MapName)
	b = appendCString(b, info.Folder)
	b = appendCString(b, info.Game)
	b = append(b, byte(info.Players), byte(info.MaxPlayers), info.Protocol, byte(info.ServerType), byte(info.Environment))
	if info.Visibility {
		b = append(b, 1)
	} else {
		b = append(b, 0)
	}
	b = append(b, 0) // no mod
	if info.VAC {
		b = append(b, 1)
	} else {
		b = append(b, 0)
	}
	return frameSingle(append(b, info.Bots))
}

func TestLoopbackSourceInfo(t *testing.T) {
	expectedReq := append([]byte{0xFF, 0xFF, 0xFF, 0xFF, wireRequestInfo}, "Source Engine Query\x00"...)
	expected := &a2s.Info{
		ResponseType: a2s.ResponseTypeSource,
		Protocol:     17,
		Name:         "Loopback Source",
		MapName:      "de_inferno",
		Folder:       "csgo",
		Game:         "Counter-Strike 2",
		AppID:        730,
		Players:      8,
		MaxPlayers:   16,
		Bots:         1,
		ServerType:   'd',
		Environment:  'l',
		VAC:          true,
		Version:      "1.40.0",
		EDF:          a2s.EDFPort | a2s.EDFKeywords,
		Port:         27015,
		Keywords:     "eu,official",
	}
	respPkt := makeSourceInfoPacket(expected)

	addr := startMockUDPServer(t, func(conn *net.UDPConn, remote *net.UDPAddr, req []byte) error {
		if bytes.Equal(req, expectedReq) {
			_, err := conn.WriteToUDP(respPkt, remote)
			return err
		}
		return nil
	})
	expected.Address = addr

	c, err := svrquery.NewClient("a2s", addr, svrquery.WithTimeout(time.Second))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, c.Close()) })

	resp, err := c.Query()
	require.NoError(t, err)
	require.Equal(t, expected, resp)
	require.Equal(t, expected.Players, resp.NumClients())
	require.Equal(t, expected.MaxPlayers, resp.MaxClients())

	mapper, ok := resp.(protocol.Mapper)
	require.True(t, ok)
	require.Equal(t, expected.MapName, mapper.Map())

	namer, ok := resp.(protocol.ServerNamer)
	require.True(t, ok)
	require.Equal(t, expected.Name, namer.ServerName())

	bots, ok := resp.(protocol.BotCounter)
	require.True(t, ok)
	require.Equal(t, int64(expected.Bots), bots.NumBotClients())
}

func TestLoopbackGoldSrcInfo(t *testing.T) {
	expected := &a2s.Info{
		ResponseType: a2s.ResponseTypeGoldSrc,
		Address:      "127.0.0.1:27015",
		Protocol:     48,
		Name:         "GoldSrc Box",
		MapName:      "de_aztec",
		Folder:       "cstrike",
		Game:         "Counter-Strike",
		Players:      14,
		MaxPlayers:   20,
		Bots:         2,
		ServerType:   'd',
		Environment:  'l',
		VAC:          true,
	}
	respPkt := makeGoldSrcInfoPacket(expected)

	addr := startMockUDPServer(t, func(conn *net.UDPConn, remote *net.UDPAddr, _ []byte) error {
		_, err := conn.WriteToUDP(respPkt, remote)
		return err
	})

	c, err := svrquery.NewClient("a2s", addr, svrquery.WithTimeout(time.Second))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, c.Close()) })

	resp, err := c.Query()
	require.NoError(t, err)
	require.Equal(t, expected, resp)

	namer, ok := resp.(protocol.ServerNamer)
	require.True(t, ok)
	require.Equal(t, expected.Name, namer.ServerName())

	bots, ok := resp.(protocol.BotCounter)
	require.True(t, ok)
	require.Equal(t, int64(expected.Bots), bots.NumBotClients())
}

func TestLoopbackChallengeRetry(t *testing.T) {
	challenge := []byte{0x12, 0x34, 0x56, 0x78}
	initialReq := append([]byte{0xFF, 0xFF, 0xFF, 0xFF, wireRequestInfo}, "Source Engine Query\x00"...)
	challengedReq := slices.Concat(initialReq, challenge)
	expected := &a2s.Info{
		ResponseType: a2s.ResponseTypeSource,
		Protocol:     17,
		Name:         "Challenged Server",
		MapName:      "de_overpass",
		Folder:       "csgo",
		Game:         "Counter-Strike 2",
		AppID:        730,
		Players:      5,
		MaxPlayers:   10,
		Bots:         1,
		ServerType:   'd',
		Environment:  'l',
		VAC:          true,
		Version:      "1.40.0",
	}
	respPkt := makeSourceInfoPacket(expected)

	var seenRequests atomic.Int32
	addr := startMockUDPServer(t, func(conn *net.UDPConn, remote *net.UDPAddr, req []byte) error {
		seenRequests.Add(1)
		switch {
		case bytes.Equal(req, initialReq):
			chalResp := frameSingle(append([]byte{wireResponseChallenge}, challenge...))
			_, err := conn.WriteToUDP(chalResp, remote)
			return err
		case bytes.Equal(req, challengedReq):
			_, err := conn.WriteToUDP(respPkt, remote)
			return err
		}
		return nil
	})
	expected.Address = addr

	c, err := svrquery.NewClient("a2s", addr, svrquery.WithTimeout(time.Second))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, c.Close()) })

	resp, err := c.Query()
	require.NoError(t, err)
	require.Equal(t, int32(2), seenRequests.Load())
	require.Equal(t, expected, resp)
}

func TestLoopbackPlayersAndRules(t *testing.T) {
	challenge := []byte{0x0A, 0x0B, 0x0C, 0x0D}
	unchallenged := []byte{0xFF, 0xFF, 0xFF, 0xFF}
	playerReq := func(chal []byte) []byte {
		return append([]byte{0xFF, 0xFF, 0xFF, 0xFF, wireRequestPlayer}, chal...)
	}
	rulesReq := func(chal []byte) []byte {
		return append([]byte{0xFF, 0xFF, 0xFF, 0xFF, wireRequestRules}, chal...)
	}

	expectedPlayers := []a2s.Player{
		{Index: 0, Name: "Alice", Score: 12, Duration: 300.5},
		{Index: 1, Name: "Bob", Score: 3, Duration: 42.25},
	}
	playersPayload := []byte{wireResponsePlayer, byte(len(expectedPlayers))}
	for _, p := range expectedPlayers {
		playersPayload = append(playersPayload, p.Index)
		playersPayload = appendCString(playersPayload, p.Name)
		playersPayload = binary.LittleEndian.AppendUint32(playersPayload, uint32(p.Score))
		playersPayload = binary.LittleEndian.AppendUint32(playersPayload, math.Float32bits(p.Duration))
	}

	expectedRules := []a2s.Rule{
		{Name: "mp_friendlyfire", Value: "0"},
		{Name: "sv_tags", Value: "competitive"},
	}
	rulesPayload := binary.LittleEndian.AppendUint16([]byte{wireResponseRules}, uint16(len(expectedRules)))
	for _, r := range expectedRules {
		rulesPayload = appendCString(rulesPayload, r.Name)
		rulesPayload = appendCString(rulesPayload, r.Value)
	}

	addr := startMockUDPServer(t, func(conn *net.UDPConn, remote *net.UDPAddr, req []byte) error {
		var resp []byte
		switch {
		case bytes.Equal(req, playerReq(unchallenged)), bytes.Equal(req, rulesReq(unchallenged)):
			resp = frameSingle(append([]byte{wireResponseChallenge}, challenge...))
		case bytes.Equal(req, playerReq(challenge)):
			resp = frameSingle(playersPayload)
		case bytes.Equal(req, rulesReq(challenge)):
			resp = frameSingle(rulesPayload)
		default:
			return nil
		}
		_, err := conn.WriteToUDP(resp, remote)
		return err
	})

	c, err := svrquery.NewClient("a2s", addr, svrquery.WithTimeout(time.Second))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, c.Close()) })

	q, ok := c.Queryer.(*a2s.Queryer)
	require.True(t, ok)

	players, err := q.QueryPlayers()
	require.NoError(t, err)
	require.Equal(t, expectedPlayers, players)

	rules, err := q.QueryRules()
	require.NoError(t, err)
	require.Equal(t, expectedRules, rules)
}

func TestLoopbackLargeUnsplitRules(t *testing.T) {
	// Build a valid unsplit A2S_RULES datagram larger than 4 KiB (~6 KiB).
	const ruleCount = 80
	val := strings.Repeat("x", 64)
	expectedRules := make([]a2s.Rule, 0, ruleCount)
	payload := binary.LittleEndian.AppendUint16([]byte{wireResponseRules}, ruleCount)
	for i := range ruleCount {
		rule := a2s.Rule{Name: fmt.Sprintf("rule_%03d", i), Value: val}
		expectedRules = append(expectedRules, rule)
		payload = appendCString(payload, rule.Name)
		payload = appendCString(payload, rule.Value)
	}
	respPkt := frameSingle(payload)
	require.Greater(t, len(respPkt), 4096)

	addr := startMockUDPServer(t, func(conn *net.UDPConn, remote *net.UDPAddr, _ []byte) error {
		_, err := conn.WriteToUDP(respPkt, remote)
		return err
	})

	c, err := svrquery.NewClient("a2s", addr, svrquery.WithTimeout(time.Second))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, c.Close()) })

	q, ok := c.Queryer.(*a2s.Queryer)
	require.True(t, ok)

	rules, err := q.QueryRules()
	require.NoError(t, err)
	require.Equal(t, expectedRules, rules)
}

func TestLoopbackStandaloneRulesReverseOrderSplit(t *testing.T) {
	// Standalone QueryRules (unknown server framing) receiving 40 uncompressed Source
	// split fragments in reverse order so fragment 0 arrives last.
	const fragCount = 40
	expectedRules := make([]a2s.Rule, 0, fragCount)
	payload := binary.LittleEndian.AppendUint16([]byte{wireResponseRules}, fragCount)
	for i := range fragCount {
		rule := a2s.Rule{Name: fmt.Sprintf("k_%02d", i), Value: strings.Repeat("v", 24)}
		expectedRules = append(expectedRules, rule)
		payload = appendCString(payload, rule.Name)
		payload = appendCString(payload, rule.Value)
	}
	full := frameSingle(payload)
	chunkSize := len(full) / fragCount

	addr := startMockUDPServer(t, func(conn *net.UDPConn, remote *net.UDPAddr, _ []byte) error {
		// Prepend fragment 0 of a stale 2-fragment stream so one active stream has
		// totalFrags=2 while the 40-fragment response is still unclassified.
		var staleFrag0 []byte
		staleFrag0 = binary.LittleEndian.AppendUint32(staleFrag0, 0xFFFFFFFE)
		staleFrag0 = binary.LittleEndian.AppendUint32(staleFrag0, 99999)
		staleFrag0 = append(staleFrag0, 2, 0)
		staleFrag0 = binary.LittleEndian.AppendUint16(staleFrag0, 1248)
		staleFrag0 = binary.LittleEndian.AppendUint32(staleFrag0, 0xFFFFFFFF)
		staleFrag0 = append(staleFrag0, wireResponseRules, 0, 0)
		if _, err := conn.WriteToUDP(staleFrag0, remote); err != nil {
			return err
		}

		for idx := fragCount - 1; idx >= 0; idx-- {
			start := idx * chunkSize
			end := start + chunkSize
			if idx == fragCount-1 {
				end = len(full)
			}
			var frag []byte
			frag = binary.LittleEndian.AppendUint32(frag, 0xFFFFFFFE)
			frag = binary.LittleEndian.AppendUint32(frag, 12345)
			frag = append(frag, byte(fragCount), byte(idx))
			frag = binary.LittleEndian.AppendUint16(frag, 1248)
			frag = append(frag, full[start:end]...)
			if _, err := conn.WriteToUDP(frag, remote); err != nil {
				return err
			}
		}
		return nil
	})

	c, err := svrquery.NewClient("a2s", addr, svrquery.WithTimeout(time.Second))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, c.Close()) })

	q, ok := c.Queryer.(*a2s.Queryer)
	require.True(t, ok)

	rules, err := q.QueryRules()
	require.NoError(t, err)
	require.Equal(t, expectedRules, rules)
}

func TestLoopbackTooManyChallenges(t *testing.T) {
	chalResp := frameSingle([]byte{wireResponseChallenge, 0xAA, 0xBB, 0xCC, 0xDD})
	addr := startMockUDPServer(t, func(conn *net.UDPConn, remote *net.UDPAddr, _ []byte) error {
		_, err := conn.WriteToUDP(chalResp, remote)
		return err
	})

	c, err := svrquery.NewClient("a2s", addr, svrquery.WithTimeout(time.Second))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, c.Close()) })

	_, err = c.Query()
	require.ErrorContains(t, err, "too many challenge responses")
}

func TestLoopbackSplitPacketSourceOutOfOrder(t *testing.T) {
	expected := &a2s.Info{
		ResponseType: a2s.ResponseTypeSource,
		Protocol:     17,
		Name:         "Split Source Server",
		MapName:      "de_vertigo",
		Folder:       "csgo",
		Game:         "Counter-Strike 2",
		AppID:        730,
		Players:      9,
		MaxPlayers:   16,
		Bots:         1,
		ServerType:   'd',
		Environment:  'l',
		VAC:          true,
		Version:      "1.40.0",
	}
	full := makeSourceInfoPacket(expected)
	mid := len(full) / 2
	part0 := full[:mid]
	part1 := full[mid:]

	makeFrag := func(id uint32, idx byte, data []byte) []byte {
		var b []byte
		b = binary.LittleEndian.AppendUint32(b, 0xFFFFFFFE)
		b = binary.LittleEndian.AppendUint32(b, id)
		b = append(b, 2, idx) // total, index
		b = binary.LittleEndian.AppendUint16(b, 1248)
		return append(b, data...)
	}

	addr := startMockUDPServer(t, func(conn *net.UDPConn, remote *net.UDPAddr, _ []byte) error {
		// Send a malformed stale fragment (invalid index >= total) from an earlier packet ID,
		// then a valid stale fragment from another ID, then packet 1, duplicate packet 1,
		// and finally packet 0 of the real response. The compressed bit on the malformed
		// fragment's ID forces Source framing so it is decoded (and rejected) immediately
		// rather than buffered as an unclassified fragment.
		var badStale []byte
		badStale = binary.LittleEndian.AppendUint32(badStale, 0xFFFFFFFE)
		badStale = binary.LittleEndian.AppendUint32(badStale, 0x80000000|998)
		badStale = append(badStale, 2, 5) // invalid index 5 for total 2
		badStale = binary.LittleEndian.AppendUint16(badStale, 1248)
		badStale = append(badStale, "corrupt"...)
		if _, err := conn.WriteToUDP(badStale, remote); err != nil {
			return err
		}
		if _, err := conn.WriteToUDP(makeFrag(999, 1, []byte("stale")), remote); err != nil {
			return err
		}
		if _, err := conn.WriteToUDP(makeFrag(42, 1, part1), remote); err != nil {
			return err
		}
		if _, err := conn.WriteToUDP(makeFrag(42, 1, part1), remote); err != nil {
			return err
		}
		_, err := conn.WriteToUDP(makeFrag(42, 0, part0), remote)
		return err
	})
	expected.Address = addr

	c, err := svrquery.NewClient("a2s", addr, svrquery.WithTimeout(time.Second))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, c.Close()) })

	resp, err := c.Query()
	require.NoError(t, err)
	require.Equal(t, expected, resp)
}

func TestLoopbackSplitPacketGoldSrc(t *testing.T) {
	expected := &a2s.Info{
		ResponseType: a2s.ResponseTypeGoldSrc,
		Address:      "127.0.0.1:27015",
		Protocol:     48,
		Name:         "Split GoldSrc",
		MapName:      "cs_italy",
		Folder:       "cstrike",
		Game:         "Counter-Strike",
		Players:      4,
		MaxPlayers:   12,
		ServerType:   'd',
		Environment:  'l',
		VAC:          true,
	}
	full := makeGoldSrcInfoPacket(expected)
	mid := len(full) / 2

	makeFrag := func(idx, total byte, data []byte) []byte {
		var b []byte
		b = binary.LittleEndian.AppendUint32(b, 0xFFFFFFFE)
		b = binary.LittleEndian.AppendUint32(b, 7)
		b = append(b, (idx<<4)|(total&0x0F))
		return append(b, data...)
	}

	addr := startMockUDPServer(t, func(conn *net.UDPConn, remote *net.UDPAddr, _ []byte) error {
		// Send fragment 1 before fragment 0 to verify out-of-order GoldSrc split detection.
		if _, err := conn.WriteToUDP(makeFrag(1, 2, full[mid:]), remote); err != nil {
			return err
		}
		_, err := conn.WriteToUDP(makeFrag(0, 2, full[:mid]), remote)
		return err
	})

	c, err := svrquery.NewClient("a2s", addr, svrquery.WithTimeout(time.Second))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, c.Close()) })

	resp, err := c.Query()
	require.NoError(t, err)
	require.Equal(t, expected, resp)
}

func TestLoopbackCompressedSplitPacket(t *testing.T) {
	// Pre-compressed bzip2 vector for a 69-byte Source A2S_INFO packet.
	bz2Data, err := hex.DecodeString(
		"425a68393141592653592bac8bc9000022ff82f010200040037840082008008eafdf0000100000a00048a9ea0069e89a6d2610d3d4f50a4f49a1a7a11a321843348d107c8b3241590cb427bdc76c098a183ae006cbb69a0f5c5e15c689ed547b98960360d104d15b79b1f0b8bb9229c284815d645e48",
	)
	require.NoError(t, err)

	var payload []byte
	payload = binary.LittleEndian.AppendUint32(payload, 69)
	payload = binary.LittleEndian.AppendUint32(payload, 0x1e6c8281)
	payload = append(payload, bz2Data...)

	mid := len(payload) / 2
	makeFrag := func(idx byte, data []byte) []byte {
		var b []byte
		b = binary.LittleEndian.AppendUint32(b, 0xFFFFFFFE)
		b = binary.LittleEndian.AppendUint32(b, 0x80000001) // compressed MSB set
		b = append(b, 2, idx)
		b = binary.LittleEndian.AppendUint16(b, 1248)
		return append(b, data...)
	}

	addr := startMockUDPServer(t, func(conn *net.UDPConn, remote *net.UDPAddr, _ []byte) error {
		if _, err := conn.WriteToUDP(makeFrag(0, payload[:mid]), remote); err != nil {
			return err
		}
		_, err := conn.WriteToUDP(makeFrag(1, payload[mid:]), remote)
		return err
	})

	c, err := svrquery.NewClient("a2s", addr, svrquery.WithTimeout(time.Second))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, c.Close()) })

	resp, err := c.Query()
	require.NoError(t, err)
	require.Equal(t, &a2s.Info{
		ResponseType: a2s.ResponseTypeSource,
		Address:      addr,
		Protocol:     17,
		Name:         "Compressed Server",
		MapName:      "de_dust2",
		Folder:       "csgo",
		Game:         "Counter-Strike",
		AppID:        730,
		Players:      10,
		MaxPlayers:   32,
		Bots:         2,
		ServerType:   'd',
		Environment:  'l',
		VAC:          true,
		Version:      "1.38.0",
	}, resp)
}

func TestLoopbackTimeout(t *testing.T) {
	// Server receives packets but never responds.
	addr := startMockUDPServer(t, func(_ *net.UDPConn, _ *net.UDPAddr, _ []byte) error { return nil })

	c, err := svrquery.NewClient("a2s", addr, svrquery.WithTimeout(50*time.Millisecond))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, c.Close()) })

	start := time.Now()
	_, err = c.Query()
	elapsed := time.Since(start)

	require.Error(t, err)
	var netErr net.Error
	require.True(t, errors.As(err, &netErr) && netErr.Timeout(), "expected timeout error, got %v", err)
	require.Less(t, elapsed, time.Second)
}

func TestLoopbackContextCancelClosesClient(t *testing.T) {
	// Server never replies; cancelling context closes client to unblock Query promptly.
	received := make(chan struct{}, 1)
	addr := startMockUDPServer(t, func(_ *net.UDPConn, _ *net.UDPAddr, _ []byte) error {
		select {
		case received <- struct{}{}:
		default:
		}
		return nil
	})

	c, err := svrquery.NewClient("a2s", addr, svrquery.WithTimeout(5*time.Second))
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	closeErrCh := make(chan error, 1)
	stop := context.AfterFunc(ctx, func() {
		closeErrCh <- c.Close()
	})
	defer stop()

	errCh := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Go(func() {
		_, qErr := c.Query()
		errCh <- qErr
	})

	select {
	case <-received:
	case <-time.After(time.Second):
		require.FailNow(t, "server did not receive query packet")
	}

	cancel()

	select {
	case qErr := <-errCh:
		require.Error(t, qErr)
	case <-time.After(time.Second):
		require.FailNow(t, "Query did not unblock after context cancellation / Close")
	}
	require.NoError(t, <-closeErrCh)
	wg.Wait()
}

func TestLoopbackVelanFrameRate(t *testing.T) {
	queryMap := func(t *testing.T, proto, mapValue string) (protocol.Responser, *a2s.Info) {
		t.Helper()
		pkt := makeSourceInfoPacket(&a2s.Info{
			ResponseType: a2s.ResponseTypeSource,
			Protocol:     17,
			Name:         "Velan Server",
			MapName:      mapValue,
			Folder:       "velan",
			Game:         "Knockout City",
			AppID:        0,
			Players:      6,
			MaxPlayers:   8,
			ServerType:   'd',
			Environment:  'l',
			VAC:          true,
			Version:      "1.0.0",
		})
		addr := startMockUDPServer(t, func(conn *net.UDPConn, remote *net.UDPAddr, _ []byte) error {
			_, err := conn.WriteToUDP(pkt, remote)
			return err
		})

		c, err := svrquery.NewClient(proto, addr, svrquery.WithTimeout(time.Second))
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, c.Close()) })

		resp, err := c.Query()
		require.NoError(t, err)
		info, ok := resp.(*a2s.Info)
		require.True(t, ok)
		return resp, info
	}

	t.Run("default_a2s_numeric_map_does_not_imply_fps", func(t *testing.T) {
		resp, info := queryMap(t, "a2s", "60.0")
		require.Equal(t, "60.0", info.Map())
		require.Nil(t, info.Performance)

		fr, ok := resp.(protocol.FrameRater)
		require.True(t, ok)
		fps, hasFPS := fr.FrameRate()
		require.False(t, hasFPS)
		require.Zero(t, fps)
	})

	t.Run("velan_fractional_fps", func(t *testing.T) {
		resp, info := queryMap(t, "a2s-velan", "59.94")
		require.Equal(t, "59.94", info.Map())
		require.NotNil(t, info.Performance)
		require.NoError(t, info.Performance.FrameRateErr)

		fr, ok := resp.(protocol.FrameRater)
		require.True(t, ok)
		fps, hasFPS := fr.FrameRate()
		require.True(t, hasFPS)
		require.InDelta(t, float32(59.94), fps, 1e-4)
	})

	t.Run("velan_zero_fps_distinguished_from_missing", func(t *testing.T) {
		resp, info := queryMap(t, "a2s-velan", "0")
		require.Equal(t, "0", info.Map())
		require.NotNil(t, info.Performance)
		require.NoError(t, info.Performance.FrameRateErr)

		fr, ok := resp.(protocol.FrameRater)
		require.True(t, ok)
		fps, hasFPS := fr.FrameRate()
		require.True(t, hasFPS)
		require.Equal(t, float32(0), fps)
	})

	checkInvalid := func(t *testing.T, mapValue string) {
		t.Helper()
		resp, info := queryMap(t, "a2s-velan", mapValue)
		require.Equal(t, mapValue, info.Map())
		require.NotNil(t, info.Performance)
		require.Error(t, info.Performance.FrameRateErr)

		fr, ok := resp.(protocol.FrameRater)
		require.True(t, ok)
		fps, hasFPS := fr.FrameRate()
		require.False(t, hasFPS)
		require.Zero(t, fps)
	}

	t.Run("velan_invalid_map", func(t *testing.T) {
		checkInvalid(t, "de_dust2")
	})

	t.Run("velan_empty_map", func(t *testing.T) {
		checkInvalid(t, "")
	})

	t.Run("velan_overflow_fps", func(t *testing.T) {
		checkInvalid(t, "1e40")
	})

	t.Run("velan_nan_fps", func(t *testing.T) {
		checkInvalid(t, "NaN")
	})

	t.Run("velan_pos_inf_fps", func(t *testing.T) {
		checkInvalid(t, "Inf")
	})

	t.Run("velan_neg_inf_fps", func(t *testing.T) {
		checkInvalid(t, "-Inf")
	})

	t.Run("velan_negative_fps", func(t *testing.T) {
		checkInvalid(t, "-1")
	})
}
