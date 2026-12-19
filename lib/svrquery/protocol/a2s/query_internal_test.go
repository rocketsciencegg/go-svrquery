package a2s

import (
	"encoding/binary"
	"fmt"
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

func TestSplitStreamPayloadSizeLimit(t *testing.T) {
	s := &splitStream{id: 1, kind: serverKindSource}
	chunk := make([]byte, 64*1024)
	total := byte(20) // 20 * 64 KiB = 1.25 MiB > 1 MiB limit

	var lastErr error
	for idx := range total {
		var frag []byte
		frag = binary.LittleEndian.AppendUint32(frag, headerSplitUint32)
		frag = binary.LittleEndian.AppendUint32(frag, 1)
		frag = append(frag, total, idx)
		frag = binary.LittleEndian.AppendUint16(frag, 1248)
		frag = append(frag, chunk...)
		if _, err := s.add(frag); err != nil {
			lastErr = err
			break
		}
	}
	require.ErrorIs(t, lastErr, errSplitPacket)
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

func TestRecordedWireFixtures(t *testing.T) {
	t.Run("source_tf2_info_players_and_split_rules", func(t *testing.T) {
		chalResp := clienttest.LoadData(t, testdataFS, "source_tf2_challenge")
		infoResp := clienttest.LoadData(t, testdataFS, "source_tf2_info")
		playersResp := clienttest.LoadData(t, testdataFS, "source_tf2_players")
		chal := chalResp[5:9]

		mc := &clienttest.MockClient{}
		mc.On("Address").Return("138.201.32.219:27015")
		mc.On("Write", buildInfoRequest(nil)).Return(25, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(chalResp, nil).Once()
		mc.On("Write", buildInfoRequest(chal)).Return(29, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(infoResp, nil).Once()

		mc.On("Write", buildChallengeRequest(requestPlayer, chal)).Return(9, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(playersResp, nil).Once()

		mc.On("Write", buildChallengeRequest(requestRules, chal)).Return(9, nil).Once()
		for i := range 5 {
			frag := clienttest.LoadData(t, testdataFS, fmt.Sprintf("source_tf2_rules_%d", i))
			mc.On("Read", mock.AnythingOfType("[]uint8")).Return(frag, nil).Once()
		}

		q := newQueryer(mc).(*Queryer)

		info, err := q.QueryInfo()
		require.NoError(t, err)
		require.Equal(t, serverKindSource, q.kind)
		require.Equal(t, &Info{
			ResponseType: ResponseTypeSource,
			Address:      "138.201.32.219:27015",
			Protocol:     17,
			Name:         "SourceOP | 2Fort 24/7 | Instant Respawn | EU",
			MapName:      "ctf_2fort",
			Folder:       "tf",
			Game:         "Team Fortress",
			AppID:        440,
			Players:      21,
			MaxPlayers:   32,
			Bots:         21,
			ServerType:   serverTypeDedicated,
			Environment:  environmentLinux,
			VAC:          true,
			Version:      "11345174",
			EDF:          EDFPort | EDFSteamID | EDFKeywords | EDFGameID,
			Port:         27015,
			SteamID:      85568392936381775,
			Keywords:     "100 Tick,24/7 2Fort,HLstatsX:CE,Instant Respawn,SourceOP,bots,ctf,increased_maxplayers,replays",
			GameID:       440,
		}, info)

		players, err := q.QueryPlayers()
		require.NoError(t, err)
		require.Len(t, players, 21)
		require.Equal(t, "Mika", players[0].Name)
		require.Equal(t, "Pyro_Pete", players[len(players)-1].Name)

		rules, err := q.QueryRules()
		require.NoError(t, err)
		require.Greater(t, len(rules), 200)
		require.Equal(t, "coop", rules[0].Name)
		mc.AssertExpectations(t)
	})

	t.Run("goldsrc_steam_info_and_split_rules", func(t *testing.T) {
		infoResp := clienttest.LoadData(t, testdataFS, "goldsrc_steam_info")
		chalResp := clienttest.LoadData(t, testdataFS, "goldsrc_steam_challenge")
		chal := chalResp[5:9]

		mc := &clienttest.MockClient{}
		mc.On("Address").Return("139.162.177.77:27015")
		mc.On("Write", buildInfoRequest(nil)).Return(25, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(infoResp, nil).Once()

		mc.On("Write", []byte{0xFF, 0xFF, 0xFF, 0xFF, requestRules, 0xFF, 0xFF, 0xFF, 0xFF}).Return(9, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(chalResp, nil).Once()
		mc.On("Write", buildChallengeRequest(requestRules, chal)).Return(9, nil).Once()
		for i := range 2 {
			frag := clienttest.LoadData(t, testdataFS, fmt.Sprintf("goldsrc_steam_rules_%d", i))
			mc.On("Read", mock.AnythingOfType("[]uint8")).Return(frag, nil).Once()
		}

		q := newQueryer(mc).(*Queryer)

		info, err := q.QueryInfo()
		require.NoError(t, err)
		require.Equal(t, serverKindGoldSrc, q.kind)
		require.Equal(t, &Info{
			ResponseType: ResponseTypeSource,
			Address:      "139.162.177.77:27015",
			Protocol:     48,
			Name:         "ROMANIA.FULLBOOST.RO V.I.P FREE",
			MapName:      "de_abaddon",
			Folder:       "cstrike",
			Game:         "Hosted by STRONG-HOST.DE",
			AppID:        10,
			Players:      25,
			MaxPlayers:   32,
			ServerType:   serverTypeDedicated,
			Environment:  environmentLinux,
			VAC:          true,
			Version:      "1.1.2.7/Stdio",
			EDF:          EDFPort,
			Port:         27015,
		}, info)

		rules, err := q.QueryRules()
		require.NoError(t, err)
		require.Greater(t, len(rules), 50)
		mc.AssertExpectations(t)
	})

	t.Run("goldsrc_legacy_dual_info_and_trailing_drain", func(t *testing.T) {
		info6D := clienttest.LoadData(t, testdataFS, "goldsrc_legacy_info_6d")
		info49 := clienttest.LoadData(t, testdataFS, "goldsrc_legacy_info_49")
		playersResp := clienttest.LoadData(t, testdataFS, "source_tf2_players")

		mc := &clienttest.MockClient{}
		mc.On("Write", buildInfoRequest(nil)).Return(25, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(info6D, nil).Once()
		mc.On("Write", []byte{0xFF, 0xFF, 0xFF, 0xFF, requestPlayer, 0xFF, 0xFF, 0xFF, 0xFF}).Return(9, nil).Once()
		// Real trailing 0x49 packet left in the UDP buffer by dual-protocol dproto/Reunion servers.
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(info49, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(playersResp, nil).Once()

		q := newQueryer(mc).(*Queryer)

		info, err := q.QueryInfo()
		require.NoError(t, err)
		require.Equal(t, serverKindGoldSrc, q.kind)
		require.Equal(t, &Info{
			ResponseType: ResponseTypeGoldSrc,
			Address:      "51.195.95.21:27015",
			Protocol:     47,
			Name:         "!#1 RS.G4A.RO RANK SYSTEM+SHOP+VIP !",
			MapName:      "de_mirage",
			Folder:       "cstrike",
			Game:         "Counter-Strike",
			Players:      20,
			MaxPlayers:   32,
			ServerType:   serverTypeDedicated,
			Environment:  environmentLinux,
		}, info)

		players, err := q.QueryPlayers()
		require.NoError(t, err)
		require.Len(t, players, 21)
		mc.AssertExpectations(t)
	})
}
