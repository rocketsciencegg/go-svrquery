package a2s

import (
	"encoding/binary"
	"encoding/hex"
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

		q := newQueryer(nil)(mc)
		got, err := q.Query()
		require.ErrorIs(t, err, wantErr)
		require.True(t, got == nil, "expected untyped nil Responser on error")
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

	_, err := newQueryer(nil)(mc).Query()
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

		q := newQueryer(nil)(mc).(*Queryer)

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

		q := newQueryer(nil)(mc).(*Queryer)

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

		q := newQueryer(nil)(mc).(*Queryer)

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

	t.Run("goldsrc_split_rules_with_interleaved_stale_info", func(t *testing.T) {
		infoResp := clienttest.LoadData(t, testdataFS, "goldsrc_steam_info")
		chalResp := clienttest.LoadData(t, testdataFS, "goldsrc_steam_challenge")
		frag0 := clienttest.LoadData(t, testdataFS, "goldsrc_steam_rules_0")
		frag1 := clienttest.LoadData(t, testdataFS, "goldsrc_steam_rules_1")
		staleInfo := clienttest.LoadData(t, testdataFS, "goldsrc_legacy_info_49")
		chal := chalResp[5:9]

		mc := &clienttest.MockClient{}
		mc.On("Address").Return("139.162.177.77:27015")
		mc.On("Write", buildInfoRequest(nil)).Return(25, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(infoResp, nil).Once()

		mc.On("Write", []byte{0xFF, 0xFF, 0xFF, 0xFF, requestRules, 0xFF, 0xFF, 0xFF, 0xFF}).Return(9, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(chalResp, nil).Once()
		mc.On("Write", buildChallengeRequest(requestRules, chal)).Return(9, nil).Once()
		// A delayed trailing 0x49 INFO arrives between RULES fragment 0 and fragment 1;
		// reassembly must keep fragment 0 and complete when fragment 1 arrives.
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(frag0, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(staleInfo, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(frag1, nil).Once()

		q := newQueryer(nil)(mc).(*Queryer)

		_, err := q.QueryInfo()
		require.NoError(t, err)

		rules, err := q.QueryRules()
		require.NoError(t, err)
		require.Greater(t, len(rules), 50)
		mc.AssertExpectations(t)
	})

	t.Run("goldsrc_split_rules_with_interleaved_split_stale_info", func(t *testing.T) {
		infoResp := clienttest.LoadData(t, testdataFS, "goldsrc_steam_info")
		chalResp := clienttest.LoadData(t, testdataFS, "goldsrc_steam_challenge")
		frag0 := clienttest.LoadData(t, testdataFS, "goldsrc_steam_rules_0")
		frag1 := clienttest.LoadData(t, testdataFS, "goldsrc_steam_rules_1")
		staleInfo := clienttest.LoadData(t, testdataFS, "goldsrc_legacy_info_49")
		chal := chalResp[5:9]

		// Split staleInfo into 7 GoldSrc fragments under a different packet ID so
		// RULES frag 0 + 7 stale INFO frags = 8 reads before RULES frag 1 arrives.
		const staleTotal = 7
		chunkSize := len(staleInfo) / staleTotal
		makeGoldSrcFrag := func(id uint32, idx, total byte, data []byte) []byte {
			var b []byte
			b = binary.LittleEndian.AppendUint32(b, headerSplitUint32)
			b = binary.LittleEndian.AppendUint32(b, id)
			b = append(b, (idx<<4)|(total&0x0F))
			return append(b, data...)
		}

		mc := &clienttest.MockClient{}
		mc.On("Address").Return("139.162.177.77:27015")
		mc.On("Write", buildInfoRequest(nil)).Return(25, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(infoResp, nil).Once()

		mc.On("Write", []byte{0xFF, 0xFF, 0xFF, 0xFF, requestRules, 0xFF, 0xFF, 0xFF, 0xFF}).Return(9, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(chalResp, nil).Once()
		mc.On("Write", buildChallengeRequest(requestRules, chal)).Return(9, nil).Once()
		// RULES frag 0, then 7 fragments of a delayed split INFO with duplicates (0..5 twice,
		// extra duplicate of 0, then 6 = 15 reads total), then RULES frag 1.
		staleFrags := make([][]byte, staleTotal)
		for idx := range staleTotal {
			start := idx * chunkSize
			end := start + chunkSize
			if idx == staleTotal-1 {
				end = len(staleInfo)
			}
			staleFrags[idx] = makeGoldSrcFrag(0x55AA, byte(idx), staleTotal, staleInfo[start:end])
		}
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(frag0, nil).Once()
		for _, idx := range []int{0, 1, 2, 3, 4, 5, 0, 1, 2, 3, 4, 5, 0, 6} {
			mc.On("Read", mock.AnythingOfType("[]uint8")).Return(staleFrags[idx], nil).Once()
		}
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(frag1, nil).Once()

		q := newQueryer(nil)(mc).(*Queryer)

		_, err := q.QueryInfo()
		require.NoError(t, err)

		rules, err := q.QueryRules()
		require.NoError(t, err)
		require.Greater(t, len(rules), 50)
		mc.AssertExpectations(t)
	})

	t.Run("source_the_ship_info_and_players", func(t *testing.T) {
		infoResp := clienttest.LoadData(t, testdataFS, "source_the_ship_info")
		playersResp := clienttest.LoadData(t, testdataFS, "source_the_ship_players")

		mc := &clienttest.MockClient{}
		mc.On("Address").Return("91.77.165.193:27015")
		mc.On("Write", buildInfoRequest(nil)).Return(25, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(infoResp, nil).Once()
		mc.On("Write", []byte{0xFF, 0xFF, 0xFF, 0xFF, requestPlayer, 0xFF, 0xFF, 0xFF, 0xFF}).Return(9, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(playersResp, nil).Once()

		q := newQueryer(nil)(mc).(*Queryer)

		info, err := q.QueryInfo()
		require.NoError(t, err)
		require.Equal(t, serverKindSource, q.kind)
		require.Equal(t, uint32(theShipAppID), q.appID)
		require.Equal(t, &Info{
			ResponseType: ResponseTypeSource,
			Address:      "91.77.165.193:27015",
			Protocol:     7,
			Name:         "+1: The Ship",
			MapName:      "andrea_doria",
			Folder:       "ship",
			Game:         "The Ship",
			AppID:        2400,
			Players:      0,
			MaxPlayers:   16,
			ServerType:   serverTypeDedicated,
			Environment:  environmentWindows,
			ShipInfo:     &ShipInfo{Mode: 0, Witnesses: 2, Duration: 1},
			Version:      "1.0.0.16",
		}, info)

		players, err := q.QueryPlayers()
		require.NoError(t, err)
		require.Equal(t, []Player{
			{Index: 0, Name: "Shipmate1", Score: 0, Duration: -1, Ship: &ShipPlayerInfo{Deaths: 2, Money: 2000}},
			{Index: 1, Name: "Shipmate2", Score: 1, Duration: -1, Ship: &ShipPlayerInfo{Deaths: 0, Money: 1525}},
			{Index: 2, Name: "Shipmate3", Score: 0, Duration: -1, Ship: &ShipPlayerInfo{Deaths: 0, Money: 2050}},
			{Index: 3, Name: "Shipmate4", Score: 0, Duration: -1, Ship: &ShipPlayerInfo{Deaths: 1, Money: 1390}},
			{Index: 4, Name: "Shipmate5", Score: 2, Duration: -1, Ship: &ShipPlayerInfo{Deaths: 0, Money: 3235}},
		}, players)

		// Truncating the trailing The Ship (deaths, money) array must fail strictly.
		partial, err := q.parsePlayers(playersResp[4 : len(playersResp)-4])
		require.ErrorIs(t, err, errPacketTooShort)
		require.Nil(t, partial)
		mc.AssertExpectations(t)
	})

	t.Run("source_the_ship_players_without_prior_info", func(t *testing.T) {
		playersResp := clienttest.LoadData(t, testdataFS, "source_the_ship_players")

		mc := &clienttest.MockClient{}
		mc.On("Write", []byte{0xFF, 0xFF, 0xFF, 0xFF, requestPlayer, 0xFF, 0xFF, 0xFF, 0xFF}).Return(9, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(playersResp, nil).Once()

		q := newQueryer(nil)(mc).(*Queryer)
		players, err := q.QueryPlayers()
		require.NoError(t, err)
		// Without a prior QueryInfo to identify AppID 2400, standard player fields
		// decode cleanly and Ship remains nil rather than reporting zero stats.
		require.Equal(t, []Player{
			{Index: 0, Name: "Shipmate1", Score: 0, Duration: -1},
			{Index: 1, Name: "Shipmate2", Score: 1, Duration: -1},
			{Index: 2, Name: "Shipmate3", Score: 0, Duration: -1},
			{Index: 3, Name: "Shipmate4", Score: 0, Duration: -1},
			{Index: 4, Name: "Shipmate5", Score: 2, Duration: -1},
		}, players)
		mc.AssertExpectations(t)
	})
}

func TestVariantComposition(t *testing.T) {
	t.Run("velan_composes_with_rust_keywords", func(t *testing.T) {
		wire := &Info{
			ResponseType: ResponseTypeSource,
			Protocol:     17,
			Name:         "Velan Rust Hybrid",
			MapName:      "60.5",
			Folder:       "rust",
			Game:         "Rust",
			Players:      255,
			MaxPlayers:   255,
			ServerType:   serverTypeDedicated,
			Environment:  environmentLinux,
			VAC:          true,
			Version:      "1.0",
			EDF:          EDFKeywords,
			Keywords:     "rust,cp312,mp500",
		}
		resp := append([]byte{0xFF, 0xFF, 0xFF, 0xFF}, buildSourceInfoPayload(wire)...)

		mc := &clienttest.MockClient{}
		mc.On("Address").Return("127.0.0.1:27015")
		mc.On("Write", buildInfoRequest(nil)).Return(25, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(resp, nil).Once()

		q := newQueryer(&velanVariant)(mc).(*Queryer)
		info, err := q.QueryInfo()
		require.NoError(t, err)
		require.Equal(t, int64(312), info.NumClients())
		require.Equal(t, int64(500), info.MaxClients())
		require.Equal(t, "60.5", info.Map())

		fps, ok := info.FrameRate()
		require.True(t, ok)
		require.InDelta(t, float32(60.5), fps, 1e-5)
		require.NoError(t, info.Performance.FrameRateErr)
		mc.AssertExpectations(t)
	})

	t.Run("standalone_parse_info_does_not_apply_velan", func(t *testing.T) {
		wire := &Info{
			ResponseType: ResponseTypeSource,
			Protocol:     17,
			Name:         "Numeric Map Server",
			MapName:      "60.0",
			Folder:       "game",
			Game:         "Game",
			Players:      1,
			MaxPlayers:   10,
			ServerType:   serverTypeDedicated,
			Environment:  environmentLinux,
			Version:      "1.0",
		}
		var q Queryer
		info, err := q.parseInfo(buildSourceInfoPayload(wire))
		require.NoError(t, err)
		require.Equal(t, "60.0", info.Map())
		require.Nil(t, info.Performance)
		fps, ok := info.FrameRate()
		require.False(t, ok)
		require.Zero(t, fps)
	})
}

func TestSourceSplitHeaderLayouts(t *testing.T) {
	expectedRules := []Rule{
		{Name: "mp_timelimit", Value: "30"},
		{Name: "sv_gravity", Value: "800"},
	}
	full := []byte{0xFF, 0xFF, 0xFF, 0xFF, responseRules}
	full = binary.LittleEndian.AppendUint16(full, uint16(len(expectedRules)))
	for _, r := range expectedRules {
		full = appendCString(full, r.Name)
		full = appendCString(full, r.Value)
	}
	mid := len(full) / 2

	makeSource12 := func(id uint32, idx, total byte, data []byte) []byte {
		var b []byte
		b = binary.LittleEndian.AppendUint32(b, headerSplitUint32)
		b = binary.LittleEndian.AppendUint32(b, id)
		b = append(b, total, idx)
		b = binary.LittleEndian.AppendUint16(b, 1248)
		return append(b, data...)
	}
	makeSource10 := func(id uint32, idx, total byte, data []byte) []byte {
		var b []byte
		b = binary.LittleEndian.AppendUint32(b, headerSplitUint32)
		b = binary.LittleEndian.AppendUint32(b, id)
		b = append(b, total, idx)
		return append(b, data...)
	}

	t.Run("standard_12_byte_late_fragment_zero", func(t *testing.T) {
		mc := &clienttest.MockClient{}
		mc.On("Write", []byte{0xFF, 0xFF, 0xFF, 0xFF, requestRules, 0xFF, 0xFF, 0xFF, 0xFF}).Return(9, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(makeSource12(101, 1, 2, full[mid:]), nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(makeSource12(101, 0, 2, full[:mid]), nil).Once()

		q := newQueryer(nil)(mc).(*Queryer)
		rules, err := q.QueryRules()
		require.NoError(t, err)
		require.Equal(t, expectedRules, rules)
		mc.AssertExpectations(t)
	})

	t.Run("legacy_10_byte_late_fragment_zero", func(t *testing.T) {
		mc := &clienttest.MockClient{}
		mc.On("Write", []byte{0xFF, 0xFF, 0xFF, 0xFF, requestRules, 0xFF, 0xFF, 0xFF, 0xFF}).Return(9, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(makeSource10(202, 1, 2, full[mid:]), nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(makeSource10(202, 0, 2, full[:mid]), nil).Once()

		q := newQueryer(nil)(mc).(*Queryer)
		rules, err := q.QueryRules()
		require.NoError(t, err)
		require.Equal(t, expectedRules, rules)
		mc.AssertExpectations(t)
	})

	t.Run("legacy_10_byte_after_info_appid_240_proto_7", func(t *testing.T) {
		infoResp := append([]byte{0xFF, 0xFF, 0xFF, 0xFF}, buildSourceInfoPayload(&Info{
			ResponseType: ResponseTypeSource,
			Protocol:     7,
			Name:         "Legacy CSS",
			MapName:      "de_dust2",
			Folder:       "cstrike",
			Game:         "Counter-Strike: Source",
			AppID:        240,
			Players:      4,
			MaxPlayers:   16,
			ServerType:   serverTypeDedicated,
			Environment:  environmentLinux,
			Version:      "1.0.0.34",
		})...)

		mc := &clienttest.MockClient{}
		mc.On("Address").Return("127.0.0.1:27015")
		mc.On("Write", buildInfoRequest(nil)).Return(25, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(infoResp, nil).Once()
		mc.On("Write", []byte{0xFF, 0xFF, 0xFF, 0xFF, requestRules, 0xFF, 0xFF, 0xFF, 0xFF}).Return(9, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(makeSource10(303, 0, 2, full[:mid]), nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(makeSource10(303, 1, 2, full[mid:]), nil).Once()

		q := newQueryer(nil)(mc).(*Queryer)
		_, err := q.QueryInfo()
		require.NoError(t, err)
		require.Equal(t, serverKindSourceLegacy, q.kind)

		rules, err := q.QueryRules()
		require.NoError(t, err)
		require.Equal(t, expectedRules, rules)
		mc.AssertExpectations(t)
	})

	// Compressed 10-byte legacy Source split (same bzip2 fixture as TestLoopbackCompressedSplitPacket,
	// without the 2-byte split size field).
	bz2Data, err := hex.DecodeString(
		"425a68393141592653592bac8bc9000022ff82f010200040037840082008008eafdf0000100000a00048a9ea0069e89a6d2610d3d4f50a4f49a1a7a11a321843348d107c8b3241590cb427bdc76c098a183ae006cbb69a0f5c5e15c689ed547b98960360d104d15b79b1f0b8bb9229c284815d645e48",
	)
	require.NoError(t, err)
	var compressedPayload []byte
	compressedPayload = binary.LittleEndian.AppendUint32(compressedPayload, 69)
	compressedPayload = binary.LittleEndian.AppendUint32(compressedPayload, 0x1e6c8281)
	compressedPayload = append(compressedPayload, bz2Data...)
	compMid := len(compressedPayload) / 2
	compFrag0 := makeSource10(compressedFlag|1, 0, 2, compressedPayload[:compMid])
	compFrag1 := makeSource10(compressedFlag|1, 1, 2, compressedPayload[compMid:])

	expectedCompressed := &Info{
		ResponseType: ResponseTypeSource,
		Address:      "127.0.0.1:27015",
		Protocol:     17,
		Name:         "Compressed Server",
		MapName:      "de_dust2",
		Folder:       "csgo",
		Game:         "Counter-Strike",
		AppID:        730,
		Players:      10,
		MaxPlayers:   32,
		Bots:         2,
		ServerType:   serverTypeDedicated,
		Environment:  environmentLinux,
		VAC:          true,
		Version:      "1.38.0",
	}

	t.Run("legacy_10_byte_compressed_late_fragment_zero", func(t *testing.T) {
		mc := &clienttest.MockClient{}
		mc.On("Address").Return("127.0.0.1:27015")
		mc.On("Write", buildInfoRequest(nil)).Return(25, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(compFrag1, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(compFrag0, nil).Once()

		q := newQueryer(nil)(mc).(*Queryer)
		info, err := q.QueryInfo()
		require.NoError(t, err)
		require.Equal(t, expectedCompressed, info)
		mc.AssertExpectations(t)
	})

	t.Run("legacy_10_byte_compressed_after_legacy_info", func(t *testing.T) {
		legacyInfoResp := append([]byte{0xFF, 0xFF, 0xFF, 0xFF}, buildSourceInfoPayload(&Info{
			ResponseType: ResponseTypeSource,
			Protocol:     7,
			Name:         "Legacy CSS",
			MapName:      "de_dust2",
			Folder:       "cstrike",
			Game:         "Counter-Strike: Source",
			AppID:        240,
			Players:      4,
			MaxPlayers:   16,
			ServerType:   serverTypeDedicated,
			Environment:  environmentLinux,
			Version:      "1.0.0.34",
		})...)

		mc := &clienttest.MockClient{}
		mc.On("Address").Return("127.0.0.1:27015")
		mc.On("Write", buildInfoRequest(nil)).Return(25, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(legacyInfoResp, nil).Once()
		mc.On("Write", buildInfoRequest(nil)).Return(25, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(compFrag0, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(compFrag1, nil).Once()

		q := newQueryer(nil)(mc).(*Queryer)
		_, err := q.QueryInfo()
		require.NoError(t, err)
		require.Equal(t, serverKindSourceLegacy, q.kind)

		info, err := q.QueryInfo()
		require.NoError(t, err)
		require.Equal(t, expectedCompressed, info)
		mc.AssertExpectations(t)
	})

	t.Run("truncated_appid_with_edf_gameid_uses_source_framing", func(t *testing.T) {
		// GameID 393380 (Squad) has low 16 bits == 164 (< 200); EDF GameID must take
		// precedence over truncated AppID so Source 12-byte split framing is selected.
		infoResp := append([]byte{0xFF, 0xFF, 0xFF, 0xFF}, buildSourceInfoPayload(&Info{
			ResponseType: ResponseTypeSource,
			Protocol:     17,
			Name:         "Squad Server",
			MapName:      "Yehorivka",
			Folder:       "squad",
			Game:         "Squad",
			AppID:        164, // 393380 & 0xFFFF
			Players:      80,
			MaxPlayers:   100,
			ServerType:   serverTypeDedicated,
			Environment:  environmentLinux,
			Version:      "1.0",
			EDF:          EDFGameID,
			GameID:       393380,
		})...)

		mc := &clienttest.MockClient{}
		mc.On("Address").Return("127.0.0.1:27015")
		mc.On("Write", buildInfoRequest(nil)).Return(25, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(infoResp, nil).Once()
		mc.On("Write", []byte{0xFF, 0xFF, 0xFF, 0xFF, requestRules, 0xFF, 0xFF, 0xFF, 0xFF}).Return(9, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(makeSource12(404, 0, 2, full[:mid]), nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(makeSource12(404, 1, 2, full[mid:]), nil).Once()

		q := newQueryer(nil)(mc).(*Queryer)
		info, err := q.QueryInfo()
		require.NoError(t, err)
		require.Equal(t, uint16(164), info.AppID)
		require.Equal(t, uint64(393380), info.GameID)
		require.Equal(t, serverKindSource, q.kind)
		require.Equal(t, uint32(393380), q.appID)

		rules, err := q.QueryRules()
		require.NoError(t, err)
		require.Equal(t, expectedRules, rules)
		mc.AssertExpectations(t)
	})

	t.Run("goldsrc_high_bit_id_in_order_without_info", func(t *testing.T) {
		frag0 := clienttest.LoadData(t, testdataFS, "goldsrc_steam_rules_0")
		frag1 := clienttest.LoadData(t, testdataFS, "goldsrc_steam_rules_1")
		frag0[7] |= 0x80 // set MSB of little-endian uint32 packet ID
		frag1[7] |= 0x80

		mc := &clienttest.MockClient{}
		mc.On("Write", []byte{0xFF, 0xFF, 0xFF, 0xFF, requestRules, 0xFF, 0xFF, 0xFF, 0xFF}).Return(9, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(frag0, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(frag1, nil).Once()

		q := newQueryer(nil)(mc).(*Queryer)
		rules, err := q.QueryRules()
		require.NoError(t, err)
		require.Greater(t, len(rules), 50)
		mc.AssertExpectations(t)
	})

	t.Run("goldsrc_high_bit_id_reverse_order_without_info", func(t *testing.T) {
		frag0 := clienttest.LoadData(t, testdataFS, "goldsrc_steam_rules_0")
		frag1 := clienttest.LoadData(t, testdataFS, "goldsrc_steam_rules_1")
		frag0[7] |= 0x80
		frag1[7] |= 0x80

		mc := &clienttest.MockClient{}
		mc.On("Write", []byte{0xFF, 0xFF, 0xFF, 0xFF, requestRules, 0xFF, 0xFF, 0xFF, 0xFF}).Return(9, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(frag1, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(frag0, nil).Once()

		q := newQueryer(nil)(mc).(*Queryer)
		rules, err := q.QueryRules()
		require.NoError(t, err)
		require.Greater(t, len(rules), 50)
		mc.AssertExpectations(t)
	})
}

func TestStaleInfoBudgetSharedAcrossSingleAndSplit(t *testing.T) {
	infoResp := clienttest.LoadData(t, testdataFS, "goldsrc_steam_info")
	chalResp := clienttest.LoadData(t, testdataFS, "goldsrc_steam_challenge")
	frag0 := clienttest.LoadData(t, testdataFS, "goldsrc_steam_rules_0")
	frag1 := clienttest.LoadData(t, testdataFS, "goldsrc_steam_rules_1")
	staleInfo := clienttest.LoadData(t, testdataFS, "goldsrc_legacy_info_49")
	chal := chalResp[5:9]

	t.Run("four_mixed_stale_info_replies_succeed", func(t *testing.T) {
		mc := &clienttest.MockClient{}
		mc.On("Address").Return("139.162.177.77:27015")
		mc.On("Write", buildInfoRequest(nil)).Return(25, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(infoResp, nil).Once()
		mc.On("Write", []byte{0xFF, 0xFF, 0xFF, 0xFF, requestRules, 0xFF, 0xFF, 0xFF, 0xFF}).Return(9, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(chalResp, nil).Once()
		mc.On("Write", buildChallengeRequest(requestRules, chal)).Return(9, nil).Once()
		// 1 leading single stale INFO + RULES frag 0 + 3 mid-split stale INFOs = 4 total (at limit), then RULES frag 1.
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(staleInfo, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(frag0, nil).Once()
		for range 3 {
			mc.On("Read", mock.AnythingOfType("[]uint8")).Return(staleInfo, nil).Once()
		}
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(frag1, nil).Once()

		q := newQueryer(nil)(mc).(*Queryer)
		_, err := q.QueryInfo()
		require.NoError(t, err)

		rules, err := q.QueryRules()
		require.NoError(t, err)
		require.Greater(t, len(rules), 50)
		mc.AssertExpectations(t)
	})

	t.Run("five_mixed_stale_info_replies_fail", func(t *testing.T) {
		mc := &clienttest.MockClient{}
		mc.On("Address").Return("139.162.177.77:27015")
		mc.On("Write", buildInfoRequest(nil)).Return(25, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(infoResp, nil).Once()
		mc.On("Write", []byte{0xFF, 0xFF, 0xFF, 0xFF, requestRules, 0xFF, 0xFF, 0xFF, 0xFF}).Return(9, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(chalResp, nil).Once()
		mc.On("Write", buildChallengeRequest(requestRules, chal)).Return(9, nil).Once()
		// 1 leading single stale INFO + RULES frag 0 + 4 mid-split stale INFOs = 5 total (over limit).
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(staleInfo, nil).Once()
		mc.On("Read", mock.AnythingOfType("[]uint8")).Return(frag0, nil).Once()
		for range 4 {
			mc.On("Read", mock.AnythingOfType("[]uint8")).Return(staleInfo, nil).Once()
		}

		q := newQueryer(nil)(mc).(*Queryer)
		_, err := q.QueryInfo()
		require.NoError(t, err)

		_, err = q.QueryRules()
		require.ErrorIs(t, err, errUnexpectedResponse)
		mc.AssertExpectations(t)
	})
}

func BenchmarkQueryInfoChallenged(b *testing.B) {
	chalResp := clienttest.LoadData(b, testdataFS, "source_tf2_challenge")
	infoResp := clienttest.LoadData(b, testdataFS, "source_tf2_info")

	b.ReportAllocs()
	for b.Loop() {
		sc := &sliceClient{pkts: [][]byte{chalResp, infoResp}}
		q := newQueryer(nil)(sc).(*Queryer)
		info, err := q.QueryInfo()
		require.NoError(b, err)
		require.Equal(b, uint16(440), info.AppID)
	}
}
