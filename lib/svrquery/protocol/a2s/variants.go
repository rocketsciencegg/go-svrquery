package a2s

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// variant defines optional game- or protocol-variant hooks applied during A2S decoding.
type variant struct {
	parseInfoExt  func(r *packetReader, info *Info) error
	postParseInfo func(info *Info)
	parsePlayers  func(r *packetReader, players []Player) error
}

var (
	theShipVariant = variant{
		parseInfoExt: parseTheShipInfoExt,
		parsePlayers: parseTheShipPlayersExt,
	}

	rustVariant = variant{
		postParseInfo: applyRustKeywordOverrides,
	}

	velanVariant = variant{
		postParseInfo: applyVelanFrameRate,
	}
)

// variantForAppID returns the automatic variant for known Steam AppIDs, or nil if none applies.
func variantForAppID(appID uint16) *variant {
	switch appID {
	case theShipAppID:
		return &theShipVariant
	default:
		return nil
	}
}

// applyAutoPostParseInfo runs automatic post-decode info hooks matched from parsed fields.
func applyAutoPostParseInfo(info *Info) {
	if strings.HasPrefix(info.Keywords, "rust") && rustVariant.postParseInfo != nil {
		rustVariant.postParseInfo(info)
	}
}

// parseTheShipInfoExt reads the three game-specific bytes (mode, witnesses, duration)
// included between VAC and Version in The Ship (AppID 2400) A2S_INFO responses:
// https://developer.valvesoftware.com/wiki/Server_queries#A2S_INFO
func parseTheShipInfoExt(r *packetReader, info *Info) error {
	ship := &ShipInfo{}
	var err error
	if ship.Mode, err = r.readByte(); err != nil {
		return fmt.Errorf("read ship mode: %w", err)
	}
	if ship.Witnesses, err = r.readByte(); err != nil {
		return fmt.Errorf("read ship witnesses: %w", err)
	}
	if ship.Duration, err = r.readByte(); err != nil {
		return fmt.Errorf("read ship duration: %w", err)
	}
	info.ShipInfo = ship
	return nil
}

// parseTheShipPlayersExt reads the trailing array of (deaths, money) int32 pairs
// appended after the standard player records in The Ship (AppID 2400) A2S_PLAYER responses:
// https://developer.valvesoftware.com/wiki/Server_queries#A2S_PLAYER
func parseTheShipPlayersExt(r *packetReader, players []Player) error {
	for i := range players {
		deaths, err := r.readInt32()
		if err != nil {
			return fmt.Errorf("read ship player deaths: %w", err)
		}
		money, err := r.readInt32()
		if err != nil {
			return fmt.Errorf("read ship player money: %w", err)
		}
		players[i].Ship = &ShipPlayerInfo{
			Deaths: deaths,
			Money:  money,
		}
	}
	return nil
}

// applyRustKeywordOverrides matches qstat's handling of Rust servers that encode
// player counts >255 in comma-separated EDF keywords (cp<N> and mp<N>):
// https://github.com/Unity-Technologies/qstat/blob/master/a2s.c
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

// applyVelanFrameRate parses the raw MapName field as a float32 frame rate for a2s-velan,
// preserving MapName and recording a diagnostic error without failing the query on invalid inputs.
func applyVelanFrameRate(info *Info) {
	perf := info.Performance
	if perf == nil {
		perf = &PerformanceInfo{}
		info.Performance = perf
	}

	raw := info.MapName
	if raw == "" {
		perf.FrameRateErr = fmt.Errorf("parse velan frame rate: empty map field")
		return
	}

	v, err := strconv.ParseFloat(raw, 32)
	if err != nil {
		perf.FrameRateErr = fmt.Errorf("parse velan frame rate %q: %w", raw, err)
		return
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		perf.FrameRateErr = fmt.Errorf("parse velan frame rate %q: non-finite value", raw)
		return
	}
	if v < 0 {
		perf.FrameRateErr = fmt.Errorf("parse velan frame rate %q: negative value", raw)
		return
	}

	fps := float32(v)
	perf.FrameRate = &fps
}
