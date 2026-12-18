package a2s

import (
	"encoding/binary"
	"math"
	"os"
	"testing"

	"github.com/multiplay/go-svrquery/lib/svrquery/clienttest"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestQueryErrors(t *testing.T) {
	check := func(t *testing.T, resp []byte, wantErr error) {
		t.Helper()
		mc := &clienttest.MockClient{}
		mc.On("Write", mock.AnythingOfType("[]uint8")).Return(25, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(resp, nil).Once()

		q := newQueryer(mc)
		_, err := q.Query()
		require.ErrorIs(t, err, wantErr)
		mc.AssertExpectations(t)
	}

	t.Run("packet_too_short_header", func(t *testing.T) {
		check(t, []byte{0xFF, 0xFF}, errPacketTooShort)
	})

	t.Run("invalid_header", func(t *testing.T) {
		check(t, []byte{0x01, 0x02, 0x03, 0x04, 0x49}, errInvalidHeader)
	})

	t.Run("empty_payload_after_header", func(t *testing.T) {
		check(t, []byte{0xFF, 0xFF, 0xFF, 0xFF}, errPacketTooShort)
	})

	t.Run("truncated_challenge", func(t *testing.T) {
		check(t, []byte{0xFF, 0xFF, 0xFF, 0xFF, responseChallenge, 0x01, 0x02}, errPacketTooShort)
	})

	t.Run("unexpected_response_type", func(t *testing.T) {
		check(t, []byte{0xFF, 0xFF, 0xFF, 0xFF, 0x5A, 0x00}, errUnexpectedResponse)
	})
}

func TestQueryPlayersAndRulesWithChallenge(t *testing.T) {
	challenge := []byte{0xDE, 0xAD, 0xBE, 0xEF}
	chalResp := append([]byte{0xFF, 0xFF, 0xFF, 0xFF, responseChallenge}, challenge...)

	playerResp := []byte{0xFF, 0xFF, 0xFF, 0xFF, responsePlayer, 1, 0}
	playerResp = appendCString(playerResp, "PlayerOne")
	playerResp = binary.LittleEndian.AppendUint32(playerResp, uint32(15))
	playerResp = binary.LittleEndian.AppendUint32(playerResp, math.Float32bits(60.0))

	rulesResp := []byte{0xFF, 0xFF, 0xFF, 0xFF, responseRules}
	rulesResp = binary.LittleEndian.AppendUint16(rulesResp, 1)
	rulesResp = appendCString(rulesResp, "sv_cheats")
	rulesResp = appendCString(rulesResp, "0")

	mc := &clienttest.MockClient{}
	// QueryPlayers sends invalid challenge (-1), receives challenge, resends with challenge.
	mc.On("Write", []byte{0xFF, 0xFF, 0xFF, 0xFF, requestPlayer, 0xFF, 0xFF, 0xFF, 0xFF}).Return(9, nil).Once()
	mc.On("Read", mock.AnythingOfType("[]uint8")).Return(chalResp, nil).Once()
	mc.On("Write", append([]byte{0xFF, 0xFF, 0xFF, 0xFF, requestPlayer}, challenge...)).Return(9, nil).Once()
	mc.On("Read", mock.AnythingOfType("[]uint8")).Return(playerResp, nil).Once()

	// QueryRules reuses the cached challenge directly.
	mc.On("Write", append([]byte{0xFF, 0xFF, 0xFF, 0xFF, requestRules}, challenge...)).Return(9, nil).Once()
	mc.On("Read", mock.AnythingOfType("[]uint8")).Return(rulesResp, nil).Once()

	q := newQueryer(mc).(*Queryer)

	players, err := q.QueryPlayers()
	require.NoError(t, err)
	require.Equal(t, []Player{{Index: 0, Name: "PlayerOne", Score: 15, Duration: 60.0}}, players)

	rules, err := q.QueryRules()
	require.NoError(t, err)
	require.Equal(t, []Rule{{Name: "sv_cheats", Value: "0"}}, rules)

	mc.AssertExpectations(t)
}

func TestModernGoldSrcAppIDUsesGoldSrcSplitFraming(t *testing.T) {
	// Modern Steam GoldSrc servers (e.g. CS 1.6, AppID 10) answer A2S_INFO with
	// Source 0x49 format, then send subsequent split A2S_RULES using 9-byte GoldSrc headers.
	cs16Info := &Info{
		ResponseType: ResponseTypeSource,
		Protocol:     48,
		Name:         "CS 1.6 Steam",
		MapName:      "de_dust2",
		Folder:       "cstrike",
		Game:         "Counter-Strike",
		AppID:        10,
		Players:      16,
		MaxPlayers:   32,
		ServerType:   serverTypeDedicated,
		Environment:  environmentLinux,
		VAC:          true,
		Version:      "1.1.2.7/Stdio",
	}
	infoResp := append([]byte{0xFF, 0xFF, 0xFF, 0xFF}, buildSourceInfoPayload(cs16Info)...)

	rulesFull := []byte{0xFF, 0xFF, 0xFF, 0xFF, responseRules}
	rulesFull = binary.LittleEndian.AppendUint16(rulesFull, 2)
	rulesFull = appendCString(rulesFull, "mp_timelimit")
	rulesFull = appendCString(rulesFull, "30")
	rulesFull = appendCString(rulesFull, "sv_alltalk")
	rulesFull = appendCString(rulesFull, "1")

	mid := len(rulesFull) / 2
	makeGoldSrcFrag := func(idx, total byte, data []byte) []byte {
		var b []byte
		b = binary.LittleEndian.AppendUint32(b, headerSplitUint32)
		b = binary.LittleEndian.AppendUint32(b, 99)
		b = append(b, (idx<<4)|(total&0x0F))
		return append(b, data...)
	}

	mc := &clienttest.MockClient{}
	mc.On("Address").Return("127.0.0.1:27015")
	mc.On("Write", buildInfoRequest(nil)).Return(25, nil).Once()
	mc.On("Read", mock.AnythingOfType("[]uint8")).Return(infoResp, nil).Once()
	mc.On("Write", []byte{0xFF, 0xFF, 0xFF, 0xFF, requestRules, 0xFF, 0xFF, 0xFF, 0xFF}).Return(9, nil).Once()
	mc.On("Read", mock.AnythingOfType("[]uint8")).Return(makeGoldSrcFrag(0, 2, rulesFull[:mid]), nil).Once()
	mc.On("Read", mock.AnythingOfType("[]uint8")).Return(makeGoldSrcFrag(1, 2, rulesFull[mid:]), nil).Once()

	q := newQueryer(mc).(*Queryer)
	info, err := q.QueryInfo()
	require.NoError(t, err)
	require.Equal(t, serverKindGoldSrc, q.kind)
	require.Equal(t, uint16(10), info.AppID)

	rules, err := q.QueryRules()
	require.NoError(t, err)
	require.Equal(t, []Rule{
		{Name: "mp_timelimit", Value: "30"},
		{Name: "sv_alltalk", Value: "1"},
	}, rules)
	mc.AssertExpectations(t)
}

func TestSplitPacketFailurePreservesCause(t *testing.T) {
	// A single-fragment compressed split response with a truncated compressed header
	// fails decompression; the following read times out. Both errors must be reported.
	var frag []byte
	frag = binary.LittleEndian.AppendUint32(frag, headerSplitUint32)
	frag = binary.LittleEndian.AppendUint32(frag, compressedFlag|1)
	frag = append(frag, 1, 0) // total, index
	frag = binary.LittleEndian.AppendUint16(frag, 1248)
	frag = append(frag, 1, 2, 3)

	mc := &clienttest.MockClient{}
	mc.On("Write", mock.AnythingOfType("[]uint8")).Return(25, nil).Once()
	mc.On("Read", mock.AnythingOfType("[]uint8")).Return(frag, nil).Once()
	mc.On("Read", mock.AnythingOfType("[]uint8")).Return([]byte(nil), os.ErrDeadlineExceeded).Once()

	_, err := newQueryer(mc).Query()
	require.ErrorIs(t, err, errDecompression)
	require.ErrorIs(t, err, os.ErrDeadlineExceeded)
	mc.AssertExpectations(t)
}

func TestDecompressSplitPayloadErrors(t *testing.T) {
	_, err := decompressSplitPayload([]byte{1, 2, 3})
	require.ErrorIs(t, err, errDecompression)

	// Size exceeds limit.
	var oversized []byte
	oversized = binary.LittleEndian.AppendUint32(oversized, uint32(maxDecompressedSize+1))
	oversized = binary.LittleEndian.AppendUint32(oversized, 0)
	_, err = decompressSplitPayload(oversized)
	require.ErrorIs(t, err, errDecompression)

	// Bad CRC / invalid bzip2 stream.
	var badStream []byte
	badStream = binary.LittleEndian.AppendUint32(badStream, 10)
	badStream = binary.LittleEndian.AppendUint32(badStream, 0x12345678)
	badStream = append(badStream, "not-bzip2-data"...)
	_, err = decompressSplitPayload(badStream)
	require.ErrorIs(t, err, errDecompression)
}
