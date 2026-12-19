package a2s

import (
	"encoding/binary"
	"encoding/json"
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

// appendCString appends s followed by a NUL terminator to b.
func appendCString(b []byte, s string) []byte {
	b = append(b, s...)
	return append(b, 0)
}

// buildSourceInfoPayload encodes a Source Engine (0x49) A2S_INFO response payload from info.
func buildSourceInfoPayload(info *Info) []byte {
	var b []byte
	b = append(b, byte(ResponseTypeSource), info.Protocol)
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
	if info.ShipInfo != nil {
		b = append(b, info.ShipInfo.Mode, info.ShipInfo.Witnesses, info.ShipInfo.Duration)
	}
	b = appendCString(b, info.Version)
	if info.EDF != 0 {
		b = append(b, byte(info.EDF))
		if info.HasEDF(EDFPort) {
			b = binary.LittleEndian.AppendUint16(b, info.Port)
		}
		if info.HasEDF(EDFSteamID) {
			b = binary.LittleEndian.AppendUint64(b, info.SteamID)
		}
		if info.HasEDF(EDFSourceTV) {
			b = binary.LittleEndian.AppendUint16(b, info.SourceTVPort)
			b = appendCString(b, info.SourceTVName)
		}
		if info.HasEDF(EDFKeywords) {
			b = appendCString(b, info.Keywords)
		}
		if info.HasEDF(EDFGameID) {
			b = binary.LittleEndian.AppendUint64(b, info.GameID)
		}
	}
	return b
}

// buildGoldSrcInfoPayload encodes a GoldSrc (0x6D) A2S_INFO response payload from info.
func buildGoldSrcInfoPayload(info *Info) []byte {
	var b []byte
	b = append(b, byte(ResponseTypeGoldSrc))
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
	if info.ModInfo != nil {
		b = append(b, 1)
		b = appendCString(b, info.ModInfo.Link)
		b = appendCString(b, info.ModInfo.DownloadLink)
		b = append(b, 0) // NUL separator
		b = binary.LittleEndian.AppendUint32(b, info.ModInfo.Version)
		b = binary.LittleEndian.AppendUint32(b, info.ModInfo.Size)
		if info.ModInfo.ServerOnly {
			b = append(b, 1)
		} else {
			b = append(b, 0)
		}
		if info.ModInfo.CustomDLL {
			b = append(b, 1)
		} else {
			b = append(b, 0)
		}
	} else {
		b = append(b, 0)
	}
	if info.VAC {
		b = append(b, 1)
	} else {
		b = append(b, 0)
	}
	return append(b, info.Bots)
}

func TestParseSourceInfo(t *testing.T) {
	var q Queryer

	t.Run("without_edf", func(t *testing.T) {
		expected := &Info{
			ResponseType: ResponseTypeSource,
			Protocol:     17,
			Name:         "My TF2 Server",
			MapName:      "cp_badlands",
			Folder:       "tf",
			Game:         "Team Fortress",
			AppID:        440,
			Players:      12,
			MaxPlayers:   24,
			Bots:         2,
			ServerType:   serverTypeDedicated,
			Environment:  environmentLinux,
			VAC:          true,
			Version:      "1.0.0.9",
		}

		info, err := q.parseInfo(buildSourceInfoPayload(expected))
		require.NoError(t, err)
		require.Equal(t, expected, info)
		require.True(t, info.Is(ResponseTypeSource))
		require.False(t, info.Is(ResponseTypeGoldSrc))
		require.False(t, info.HasEDF(EDFPort))
	})

	t.Run("all_edf_flags", func(t *testing.T) {
		expected := &Info{
			ResponseType: ResponseTypeSource,
			Protocol:     17,
			Name:         "CS2 Match",
			MapName:      "de_mirage",
			Folder:       "csgo",
			Game:         "Counter-Strike 2",
			AppID:        730,
			Players:      10,
			MaxPlayers:   12,
			ServerType:   serverTypeDedicated,
			Environment:  environmentWindows,
			Visibility:   true,
			VAC:          true,
			Version:      "1.40.1.2",
			EDF:          EDFPort | EDFSteamID | EDFSourceTV | EDFKeywords | EDFGameID,
			Port:         27015,
			SteamID:      85568392920039425,
			SourceTVPort: 27020,
			SourceTVName: "GOTV Relay",
			Keywords:     "competitive,eu,128tick",
			GameID:       730,
		}

		info, err := q.parseInfo(buildSourceInfoPayload(expected))
		require.NoError(t, err)
		require.Equal(t, expected, info)
		require.True(t, info.HasEDF(EDFPort|EDFSteamID|EDFSourceTV|EDFKeywords|EDFGameID))
	})

	t.Run("rust_keyword_player_overrides", func(t *testing.T) {
		wire := &Info{
			ResponseType: ResponseTypeSource,
			Protocol:     17,
			Name:         "Rustoria Main",
			MapName:      "Procedural Map",
			Folder:       "rust",
			Game:         "Rust",
			Players:      255,
			MaxPlayers:   255,
			ServerType:   serverTypeDedicated,
			Environment:  environmentLinux,
			VAC:          true,
			Version:      "2450",
			EDF:          EDFKeywords | EDFGameID,
			Keywords:     "rust,mp500,cp312,v2450,oxide",
			GameID:       252490,
		}
		expected := *wire
		expected.Players = 312
		expected.MaxPlayers = 500

		info, err := q.parseInfo(buildSourceInfoPayload(wire))
		require.NoError(t, err)
		require.Equal(t, &expected, info)
	})

	t.Run("rust_invalid_keywords_preserve_counts", func(t *testing.T) {
		expected := &Info{
			ResponseType: ResponseTypeSource,
			Protocol:     17,
			Name:         "Rust Invalid Tags",
			MapName:      "Procedural Map",
			Folder:       "rust",
			Game:         "Rust",
			Players:      42,
			MaxPlayers:   100,
			ServerType:   serverTypeDedicated,
			Environment:  environmentLinux,
			VAC:          true,
			Version:      "2450",
			EDF:          EDFKeywords,
			Keywords:     "rust,cpabc,mp-5,cp10x,mp99y",
		}

		info, err := q.parseInfo(buildSourceInfoPayload(expected))
		require.NoError(t, err)
		require.Equal(t, expected, info)
	})

	t.Run("non_rust_keywords_do_not_override_counts", func(t *testing.T) {
		expected := &Info{
			ResponseType: ResponseTypeSource,
			Protocol:     17,
			Name:         "TF2 Server",
			MapName:      "cp_process",
			Folder:       "tf",
			Game:         "Team Fortress",
			AppID:        440,
			Players:      18,
			MaxPlayers:   24,
			ServerType:   serverTypeDedicated,
			Environment:  environmentLinux,
			VAC:          true,
			Version:      "1.0",
			EDF:          EDFKeywords,
			Keywords:     "cp100,mp200,ctf",
		}

		info, err := q.parseInfo(buildSourceInfoPayload(expected))
		require.NoError(t, err)
		require.Equal(t, expected, info)
	})

	t.Run("the_ship_mode_zero_with_edf", func(t *testing.T) {
		expected := &Info{
			ResponseType: ResponseTypeSource,
			Protocol:     7,
			Name:         "The Ship Cruise",
			MapName:      "andrea_doria",
			Folder:       "ship",
			Game:         "The Ship",
			AppID:        2400,
			Players:      4,
			MaxPlayers:   16,
			ServerType:   serverTypeDedicated,
			Environment:  environmentWindows,
			ShipInfo:     &ShipInfo{Mode: 0, Witnesses: 2, Duration: 1},
			Version:      "1.0.0.16",
			EDF:          EDFPort,
			Port:         27015,
		}

		info, err := q.parseInfo(buildSourceInfoPayload(expected))
		require.NoError(t, err)
		require.Equal(t, expected, info)
	})

	t.Run("the_ship_mode_zero_one_witness_not_misclassified_as_edf_gameid", func(t *testing.T) {
		// With Mode=0 and Witnesses=1 (0x01 == EDFGameID), a naive standard-tail probe
		// would misread Mode=0 as "" and Witnesses=1 as EDFGameID.
		expected := &Info{
			ResponseType: ResponseTypeSource,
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
			ShipInfo:     &ShipInfo{Mode: 0, Witnesses: 1, Duration: 1},
			Version:      "1.0.0.16",
		}

		info, err := q.parseInfo(buildSourceInfoPayload(expected))
		require.NoError(t, err)
		require.Equal(t, expected, info)
	})

	t.Run("the_ship_appid_collision_disambiguated_by_edf_gameid", func(t *testing.T) {
		// GameID 67936 has low 16 bits == 2400 (The Ship); EDF GameID disambiguates
		// it as a standard Source server so Version "1.0.0" is not consumed as ShipInfo.
		expected := &Info{
			ResponseType: ResponseTypeSource,
			Protocol:     17,
			Name:         "Non-Ship Server",
			MapName:      "arena",
			Folder:       "game",
			Game:         "Other Game",
			AppID:        2400, // 67936 & 0xFFFF
			Players:      12,
			MaxPlayers:   32,
			ServerType:   serverTypeDedicated,
			Environment:  environmentLinux,
			VAC:          true,
			Version:      "1.0.0",
			EDF:          EDFGameID,
			GameID:       67936,
		}

		info, err := q.parseInfo(buildSourceInfoPayload(expected))
		require.NoError(t, err)
		require.Equal(t, expected, info)
		require.Nil(t, info.ShipInfo)
	})
}

func TestParseGoldSrcInfo(t *testing.T) {
	var q Queryer

	t.Run("without_mod", func(t *testing.T) {
		expected := &Info{
			ResponseType: ResponseTypeGoldSrc,
			Address:      "192.168.1.10:27015",
			Protocol:     48,
			Name:         "Half-Life Classic",
			MapName:      "crossfire",
			Folder:       "valve",
			Game:         "Half-Life",
			Players:      6,
			MaxPlayers:   16,
			Bots:         2,
			ServerType:   serverTypeDedicated,
			Environment:  environmentLinux,
			VAC:          true,
		}

		info, err := q.parseInfo(buildGoldSrcInfoPayload(expected))
		require.NoError(t, err)
		require.Equal(t, expected, info)
		require.True(t, info.Is(ResponseTypeGoldSrc))
		require.False(t, info.Is(ResponseTypeSource))
	})

	t.Run("with_mod", func(t *testing.T) {
		expected := &Info{
			ResponseType: ResponseTypeGoldSrc,
			Address:      "10.0.0.5:27015",
			Protocol:     48,
			Name:         "CS 1.6 Public",
			MapName:      "de_dust2",
			Folder:       "cstrike",
			Game:         "Counter-Strike",
			Players:      20,
			MaxPlayers:   32,
			Bots:         4,
			ServerType:   serverTypeDedicated,
			Environment:  environmentWindows,
			Visibility:   true,
			VAC:          true,
			Mod:          true,
			ModInfo: &ModInfo{
				Link:         "https://counter-strike.net",
				DownloadLink: "https://counter-strike.net/dl",
				Version:      1,
				Size:         184000000,
				ServerOnly:   true,
				CustomDLL:    true,
			},
		}

		info, err := q.parseInfo(buildGoldSrcInfoPayload(expected))
		require.NoError(t, err)
		require.Equal(t, expected, info)
	})
}

func TestParseInfoMalformedAndTruncated(t *testing.T) {
	var q Queryer

	baseSource := &Info{
		ResponseType: ResponseTypeSource,
		Protocol:     17,
		Name:         "Srv",
		MapName:      "de_dust2",
		Folder:       "csgo",
		Game:         "CS",
		AppID:        730,
		Players:      1,
		MaxPlayers:   10,
		ServerType:   serverTypeDedicated,
		Environment:  environmentLinux,
		VAC:          true,
		Version:      "1.0",
	}
	edfOffset := len(buildSourceInfoPayload(baseSource))

	fullSource := *baseSource
	fullSource.EDF = EDFPort | EDFSteamID | EDFSourceTV | EDFKeywords | EDFGameID
	fullSource.Port = 27015
	fullSource.SteamID = 1
	fullSource.SourceTVPort = 27020
	fullSource.SourceTVName = "TV"
	fullSource.Keywords = "tag"
	fullSource.GameID = 2
	validSource := buildSourceInfoPayload(&fullSource)

	// Truncating a Source packet at any byte before the EDF boundary (or inside EDF)
	// must return errPacketTooShort (stopping right before EDF is valid without EDF).
	for cut := range len(validSource) {
		if cut == edfOffset {
			continue
		}
		_, err := q.parseInfo(validSource[:cut])
		require.ErrorIs(t, err, errPacketTooShort, "cut=%d should fail with errPacketTooShort", cut)
	}

	validGoldSrc := buildGoldSrcInfoPayload(&Info{
		ResponseType: ResponseTypeGoldSrc,
		Address:      "1.2.3.4:27015",
		Protocol:     48,
		Name:         "HL",
		MapName:      "bounce",
		Folder:       "valve",
		Game:         "Half-Life",
		Players:      1,
		MaxPlayers:   16,
		ServerType:   serverTypeDedicated,
		Environment:  environmentLinux,
		VAC:          true,
		Mod:          true,
		ModInfo:      &ModInfo{Link: "http://a", DownloadLink: "http://b", Version: 1, Size: 2, ServerOnly: true},
	})
	for cut := range len(validGoldSrc) {
		_, err := q.parseInfo(validGoldSrc[:cut])
		require.ErrorIs(t, err, errPacketTooShort, "goldsrc cut=%d should fail", cut)
	}

	_, err := q.parseInfo([]byte{0x99})
	require.ErrorIs(t, err, errUnexpectedResponse)
}

func TestParsePlayersAndRules(t *testing.T) {
	var q Queryer

	t.Run("players", func(t *testing.T) {
		var b []byte
		b = append(b, responsePlayer, 2, 0)
		b = appendCString(b, "Alice")
		b = binary.LittleEndian.AppendUint32(b, uint32(42))
		b = binary.LittleEndian.AppendUint32(b, math.Float32bits(123.5))
		b = append(b, 1)
		b = appendCString(b, "Bob")
		b = binary.LittleEndian.AppendUint32(b, ^uint32(2)) // -3 in two's complement
		b = binary.LittleEndian.AppendUint32(b, math.Float32bits(10.25))

		players, err := q.parsePlayers(b)
		require.NoError(t, err)
		require.Equal(t, []Player{
			{Index: 0, Name: "Alice", Score: 42, Duration: 123.5},
			{Index: 1, Name: "Bob", Score: -3, Duration: 10.25},
		}, players)

		_, err = q.parsePlayers(b[:len(b)-2])
		require.ErrorIs(t, err, errPacketTooShort)

		// Advertise 2 players but include only 1 complete entry; strict rejection returns nil.
		var overstated []byte
		overstated = append(overstated, responsePlayer, 2, 0)
		overstated = appendCString(overstated, "Alice")
		overstated = binary.LittleEndian.AppendUint32(overstated, uint32(42))
		overstated = binary.LittleEndian.AppendUint32(overstated, math.Float32bits(123.5))
		partialPlayers, err := q.parsePlayers(overstated)
		require.ErrorIs(t, err, errPacketTooShort)
		require.Nil(t, partialPlayers)
	})

	t.Run("rules", func(t *testing.T) {
		var b []byte
		b = append(b, responseRules)
		b = binary.LittleEndian.AppendUint16(b, 2)
		b = appendCString(b, "mp_timelimit")
		b = appendCString(b, "30")
		b = appendCString(b, "sv_gravity")
		b = appendCString(b, "800")

		rules, err := parseRules(b)
		require.NoError(t, err)
		require.Equal(t, []Rule{
			{Name: "mp_timelimit", Value: "30"},
			{Name: "sv_gravity", Value: "800"},
		}, rules)

		_, err = parseRules(b[:len(b)-1])
		require.ErrorIs(t, err, errPacketTooShort)

		// Advertise 2 rules but include only 1 complete entry; strict rejection returns nil.
		var overstated []byte
		overstated = append(overstated, responseRules)
		overstated = binary.LittleEndian.AppendUint16(overstated, 2)
		overstated = appendCString(overstated, "mp_timelimit")
		overstated = appendCString(overstated, "30")
		partialRules, err := parseRules(overstated)
		require.ErrorIs(t, err, errPacketTooShort)
		require.Nil(t, partialRules)
	})
}

func TestInfoJSONMarshaling(t *testing.T) {
	info := &Info{
		ResponseType: ResponseTypeSource,
		Name:         "Test",
		MapName:      "de_nuke",
		Players:      5,
		MaxPlayers:   16,
		ServerType:   serverTypeDedicated,
		Environment:  environmentMacAlt,
	}
	raw, err := json.Marshal(info)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"server_type":"dedicated"`)
	require.Contains(t, string(raw), `"environment":"mac"`)
	require.Contains(t, string(raw), `"map":"de_nuke"`)
}
