package a2s

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/multiplay/go-svrquery/lib/svrquery/protocol"
)

var _ protocol.Queryer = (*Queryer)(nil)

// Queryer implements [protocol.Queryer] for the A2S protocol and provides
// A2S-specific queries (A2S_INFO, A2S_PLAYER, and A2S_RULES). The value
// returned by [protocol.Get] for "a2s" (and embedded as Queryer in a
// svrquery.Client created for "a2s") is a [*Queryer].
type Queryer struct {
	c         protocol.Client
	bufSize   int
	buf       []byte
	kind      serverKind
	appID     uint32
	variant   *variant
	challenge [4]byte
	hasChal   bool
}

// newQueryer returns a [protocol.Creator] that constructs an A2S [protocol.Queryer]
// configured with the optional explicit protocol variant v.
func newQueryer(v *variant) protocol.Creator {
	return func(c protocol.Client) protocol.Queryer {
		return &Queryer{
			c:       c,
			bufSize: defaultReadBufferSize,
			variant: v,
		}
	}
}

// Query implements [protocol.Queryer] by issuing an A2S_INFO query.
func (q *Queryer) Query() (protocol.Responser, error) {
	info, err := q.QueryInfo()
	if err != nil {
		return nil, err
	}
	return info, nil
}

// QueryInfo sends an A2S_INFO request (handling S2C_CHALLENGE retries and
// split/compressed packets) and returns the parsed server [Info].
//
// Dual-protocol GoldSrc servers (e.g. dproto/Reunion) reply with both 0x6D and
// 0x49 packets to a single A2S_INFO request; QueryInfo returns the first reply
// without draining the second, so repeated QueryInfo calls on the same Queryer
// against such servers may return the trailing packet from the prior call.
// Open a fresh client per poll if strict snapshot isolation is required.
func (q *Queryer) QueryInfo() (*Info, error) {
	req := buildInfoRequest(nil)

	for attempt := range maxChallengeRetries + 1 {
		if _, err := q.c.Write(req); err != nil {
			return nil, fmt.Errorf("a2s info write: %w", err)
		}

		payload, err := q.readPacket()
		if err != nil {
			return nil, fmt.Errorf("a2s info read: %w", err)
		}
		if len(payload) < 1 {
			return nil, fmt.Errorf("a2s info empty payload: %w", errPacketTooShort)
		}

		switch payload[0] {
		case responseChallenge:
			// Reflection-mitigation challenge for A2S_INFO:
			// https://steamcommunity.com/discussions/forum/14/2974028351344359625/
			if len(payload) < 5 {
				return nil, fmt.Errorf("a2s challenge payload: %w", errPacketTooShort)
			}
			if attempt == maxChallengeRetries {
				return nil, errTooManyChallenges
			}
			copy(q.challenge[:], payload[1:5])
			q.hasChal = true
			req = buildInfoRequest(q.challenge[:])

		case byte(ResponseTypeSource),
			byte(ResponseTypeGoldSrc):
			info, err := q.parseInfo(payload)
			if err != nil {
				return nil, err
			}
			// Modern Steam GoldSrc servers (CS 1.6, HL1, TFC, etc.) reply with 0x49
			// Source info format but still use 9-byte GoldSrc split headers. Use a
			// deliberate heuristic inspired by qstat's < 200 threshold
			// (https://github.com/Unity-Technologies/qstat/blob/master/a2s.c), using the
			// 24-bit EDF GameID AppID when available so truncated 16-bit AppIDs do not
			// misclassify Source servers. Older Source servers (AppIDs 215, 17550,
			// 17700, and 240 protocol 7) omit the 2-byte split size field and use
			// 10-byte Source split headers
			// (https://developer.valvesoftware.com/wiki/Server_queries#Multi-packet_Response_Format).
			appID := effectiveAppID(info)
			switch {
			case info.Is(ResponseTypeGoldSrc) || (appID > 0 && appID < goldSrcMaxAppID):
				q.kind = serverKindGoldSrc
			case isLegacySourceSplit(appID, info.Protocol):
				q.kind = serverKindSourceLegacy
			default:
				q.kind = serverKindSource
			}
			q.appID = appID
			if info.Address == "" {
				info.Address = q.c.Address()
			}
			return info, nil

		default:
			return nil, fmt.Errorf("%w: 0x%02x", errUnexpectedResponse, payload[0])
		}
	}

	return nil, errTooManyChallenges
}

// QueryPlayers sends an A2S_PLAYER request (handling S2C_CHALLENGE negotiation)
// and returns the parsed player list. Call [Queryer.QueryInfo] first on the same
// client when game-specific player extensions (such as [Player.Ship] for The Ship)
// are needed; without a prior QueryInfo, extension fields remain nil.
func (q *Queryer) QueryPlayers() ([]Player, error) {
	payload, err := q.queryWithChallenge(requestPlayer, responsePlayer)
	if err != nil {
		return nil, err
	}
	return q.parsePlayers(payload)
}

// QueryRules sends an A2S_RULES request (handling S2C_CHALLENGE negotiation)
// and returns the parsed server rules.
func (q *Queryer) QueryRules() ([]Rule, error) {
	payload, err := q.queryWithChallenge(requestRules, responseRules)
	if err != nil {
		return nil, err
	}
	return parseRules(payload)
}

// queryWithChallenge sends a challenge-protected A2S request (such as A2S_PLAYER or A2S_RULES),
// negotiating and caching S2C_CHALLENGE tokens until the expected response type is received.
func (q *Queryer) queryWithChallenge(reqType, expectedResp byte) ([]byte, error) {
	var chal [4]byte
	if q.hasChal {
		chal = q.challenge
	} else {
		binary.LittleEndian.PutUint32(chal[:], invalidChallenge)
	}

	for attempt := range maxChallengeRetries + 1 {
		req := buildChallengeRequest(reqType, chal[:])
		if _, err := q.c.Write(req); err != nil {
			return nil, fmt.Errorf("a2s write 0x%02x: %w", reqType, err)
		}

		// Dual-protocol GoldSrc servers (e.g. dproto/Reunion) reply to a single A2S_INFO
		// with both 0x6D and 0x49 packets; share a single stale-info skip budget across
		// single and split replies so at most maxStaleInfoPackets are discarded per attempt.
		staleBudget := maxStaleInfoPackets
		var payload []byte
		for {
			var err error
			payload, err = q.readPacketFiltered(&staleBudget)
			if err != nil {
				return nil, fmt.Errorf("a2s read 0x%02x: %w", reqType, err)
			}
			if len(payload) < 1 {
				return nil, fmt.Errorf("a2s empty payload: %w", errPacketTooShort)
			}
			if isInfoResponse(payload) {
				if staleBudget > 0 {
					staleBudget--
					continue
				}
				return nil, fmt.Errorf("%w: expected 0x%02x, got 0x%02x",
					errUnexpectedResponse, expectedResp, payload[0])
			}
			break
		}

		switch payload[0] {
		case responseChallenge:
			if len(payload) < 5 {
				return nil, fmt.Errorf("a2s challenge payload: %w", errPacketTooShort)
			}
			if attempt == maxChallengeRetries {
				return nil, errTooManyChallenges
			}
			copy(chal[:], payload[1:5])
			q.challenge = chal
			q.hasChal = true

		case expectedResp:
			return payload, nil

		default:
			return nil, fmt.Errorf("%w: expected 0x%02x, got 0x%02x",
				errUnexpectedResponse, expectedResp, payload[0])
		}
	}

	return nil, errTooManyChallenges
}

// effectiveAppID returns the 24-bit AppID from EDF GameID when present, falling back
// to the 16-bit AppID field:
// https://developer.valvesoftware.com/wiki/Server_queries#A2S_INFO
func effectiveAppID(info *Info) uint32 {
	if info.HasEDF(EDFGameID) {
		if id := uint32(info.GameID & 0xFFFFFF); id != 0 {
			return id
		}
	}
	return uint32(info.AppID)
}

// isLegacySourceSplit reports whether appID and protocol identify an older Source Engine
// server whose split packets omit the 2-byte split size field (10-byte header):
// https://developer.valvesoftware.com/wiki/Server_queries#Multi-packet_Response_Format
func isLegacySourceSplit(appID uint32, protocol byte) bool {
	switch appID {
	case 215, 17550, 17700:
		return true
	case 240:
		return protocol == 7
	default:
		return false
	}
}

// isInfoResponse reports whether payload begins with a Source (0x49) or GoldSrc (0x6D) A2S_INFO response byte.
func isInfoResponse(payload []byte) bool {
	return len(payload) > 0 &&
		(payload[0] == byte(ResponseTypeSource) || payload[0] == byte(ResponseTypeGoldSrc))
}

// readPacket reads one logical A2S packet, transparently reassembling split
// (0xFFFFFFFE) and bzip2-compressed packets, and returns the payload after the
// 4-byte 0xFFFFFFFF framing header.
func (q *Queryer) readPacket() ([]byte, error) {
	return q.readPacketFiltered(nil)
}

// readBuf returns a reusable scratch read buffer sized to q.bufSize.
func (q *Queryer) readBuf() []byte {
	if len(q.buf) < q.bufSize {
		q.buf = make([]byte, q.bufSize)
	}
	return q.buf[:q.bufSize]
}

// readPacketFiltered reads one logical A2S packet; when staleBudget is non-nil,
// A2S_INFO responses arriving mid-split consume from *staleBudget without
// discarding partially assembled split streams.
func (q *Queryer) readPacketFiltered(staleBudget *int) ([]byte, error) {
	buf := q.readBuf()
	n, err := q.c.Read(buf)
	if err != nil {
		return nil, err
	}
	if n < 4 {
		return nil, errPacketTooShort
	}

	header := binary.LittleEndian.Uint32(buf[:4])
	switch header {
	case headerSingleUint32:
		return buf[4:n], nil
	case headerSplitUint32:
		return q.readSplitPacket(buf[:n], buf, staleBudget)
	default:
		return nil, fmt.Errorf("%w: 0x%08x", errInvalidHeader, header)
	}
}

// readSplitPacket reassembles a multi-fragment A2S packet starting from the
// first received fragment, tracking multiple packet IDs to tolerate stale or
// malformed UDP fragments and decompressing bzip2 payloads when flagged.
func (q *Queryer) readSplitPacket(first, buf []byte, staleBudget *int) ([]byte, error) {
	if len(first) < 9 {
		return nil, fmt.Errorf("split packet header: %w", errPacketTooShort)
	}

	streams := make(map[uint32]*splitStream)
	var lastErr error
	discardedReads := 0

	retire := func(pktID uint32, s *splitStream) {
		discardedReads += s.reads
		delete(streams, pktID)
	}

	ingest := func(raw []byte) ([]byte, bool) {
		pktID := binary.LittleEndian.Uint32(raw[4:8])
		s, ok := streams[pktID]
		if !ok {
			if len(streams) >= maxSplitPacketIDs {
				return nil, false
			}
			s = &splitStream{id: pktID, kind: q.kind}
			streams[pktID] = s
		}
		s.reads++
		done, err := s.add(raw)
		if err != nil {
			retire(pktID, s)
			lastErr = err
			return nil, false
		}
		if !done {
			return nil, false
		}
		payload, err := s.assemble()
		if err != nil {
			retire(pktID, s)
			lastErr = err
			return nil, false
		}
		if staleBudget != nil && isInfoResponse(payload) {
			if *staleBudget > 0 {
				*staleBudget--
				retire(pktID, s)
				return nil, false
			}
			// Budget exhausted: return the stale INFO so the caller fails immediately.
			return payload, true
		}
		return payload, true
	}

	// readBudget tightens the allowed reads once every active stream has a known fragment count,
	// preserving allowance for datagrams already spent on discarded streams within the hard cap.
	readBudget := func() int {
		maxKnown := 0
		for _, s := range streams {
			if s.totalFrags == 0 {
				return maxSplitPackets*2 + 4
			}
			if s.totalFrags > maxKnown {
				maxKnown = s.totalFrags
			}
		}
		if maxKnown == 0 {
			return maxSplitPackets*2 + 4
		}
		return min(maxSplitPackets*2+4, discardedReads+maxKnown*2+4)
	}

	if payload, ok := ingest(first); ok {
		return payload, nil
	}

	for reads := 1; reads < readBudget(); reads++ {
		n, err := q.c.Read(buf)
		if err != nil {
			// Preserve the protocol error from a dropped stream (e.g. CRC mismatch) alongside the read error.
			return nil, errors.Join(lastErr, err)
		}
		if n < 4 {
			lastErr = errPacketTooShort
			continue
		}

		hdr := binary.LittleEndian.Uint32(buf[:4])
		switch hdr {
		case headerSingleUint32:
			if staleBudget != nil && isInfoResponse(buf[4:n]) {
				if *staleBudget > 0 {
					*staleBudget--
					discardedReads++
					continue
				}
				return buf[4:n], nil
			}
			// A complete single-packet response arrived (e.g. after a stale split fragment).
			return buf[4:n], nil
		case headerSplitUint32:
			if n < 9 {
				lastErr = errPacketTooShort
				continue
			}
			if payload, ok := ingest(buf[:n]); ok {
				return payload, nil
			}
		default:
			lastErr = fmt.Errorf("%w: 0x%08x", errInvalidHeader, hdr)
		}
	}

	if lastErr != nil {
		return nil, lastErr
	}
	return nil, fmt.Errorf("%w: too many fragments read without completion", errSplitPacket)
}

// buildInfoRequest constructs an A2S_INFO request packet, appending challenge when non-empty.
func buildInfoRequest(challenge []byte) []byte {
	req := make([]byte, 0, 5+len(infoQueryPayload)+len(challenge))
	req = binary.LittleEndian.AppendUint32(req, headerSingleUint32)
	req = append(req, requestInfo)
	req = append(req, infoQueryPayload...)
	req = append(req, challenge...)
	return req
}

// buildChallengeRequest constructs a single-packet A2S request with the given type and 4-byte challenge.
func buildChallengeRequest(reqType byte, challenge []byte) []byte {
	req := make([]byte, 0, 5+len(challenge))
	req = binary.LittleEndian.AppendUint32(req, headerSingleUint32)
	req = append(req, reqType)
	req = append(req, challenge...)
	return req
}

// parseInfo parses an A2S_INFO response payload (starting at the response type byte,
// after the 4-byte 0xFFFFFFFF framing header) and composes automatic game variants with q.variant.
func (q *Queryer) parseInfo(payload []byte) (*Info, error) {
	r := newPacketReader(payload)
	respType, err := r.readByte()
	if err != nil {
		return nil, fmt.Errorf("read response type: %w", err)
	}

	var info *Info
	switch ResponseType(respType) {
	case ResponseTypeSource:
		info, err = q.parseSourceInfo(r)
	case ResponseTypeGoldSrc:
		info, err = parseGoldSrcInfo(r)
	default:
		return nil, fmt.Errorf("%w: expected 0x%02x or 0x%02x, got 0x%02x",
			errUnexpectedResponse, ResponseTypeSource, ResponseTypeGoldSrc, respType,
		)
	}
	if err != nil {
		return nil, err
	}

	applyAutoPostParseInfo(info)
	if q.variant != nil && q.variant.postParseInfo != nil {
		q.variant.postParseInfo(info)
	}
	return info, nil
}

// parseSourceInfo parses the body of a Source Engine (0x49) A2S_INFO response.
func (q *Queryer) parseSourceInfo(r *packetReader) (*Info, error) {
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

	auto := variantForAppID(uint32(info.AppID))
	if auto != nil && auto.parseInfoExt != nil {
		// A 16-bit AppID can be the truncated low 16 bits of a wider EDF GameID
		// (e.g. GameID 67936 & 0xFFFF == 2400). Speculatively parse the standard
		// tail on a copy and prefer it when a valid EDF GameID identifies a
		// different title.
		probeR := *r
		probeInfo := *info
		if err := parseSourceTail(&probeR, &probeInfo); err == nil &&
			probeR.remaining() == 0 &&
			probeInfo.HasEDF(EDFGameID) {
			if wideID := effectiveAppID(&probeInfo); wideID != uint32(info.AppID) && uint16(wideID) == info.AppID {
				*r = probeR
				*info = probeInfo
				return info, nil
			}
		}
		if err := auto.parseInfoExt(r, info); err != nil {
			return nil, err
		}
	}
	if q.variant != nil && q.variant != auto && q.variant.parseInfoExt != nil {
		if err := q.variant.parseInfoExt(r, info); err != nil {
			return nil, err
		}
	}

	if err := parseSourceTail(r, info); err != nil {
		return nil, err
	}

	return info, nil
}

// parseSourceTail reads the Version string and optional EDF fields of a Source A2S_INFO response.
func parseSourceTail(r *packetReader, info *Info) error {
	var err error
	if info.Version, err = r.readString(); err != nil {
		return fmt.Errorf("read version: %w", err)
	}

	// Extra Data Flag (EDF) is optional.
	if r.remaining() >= 1 {
		if err := parseEDF(r, info); err != nil {
			return err
		}
	}

	return nil
}

// parseEDF parses optional Extra Data Flag (EDF) fields into info.
func parseEDF(r *packetReader, info *Info) error {
	rawEDF, err := r.readByte()
	if err != nil {
		return fmt.Errorf("read edf: %w", err)
	}
	edf := EDF(rawEDF)
	info.EDF = edf

	// Wire order per Valve spec (https://developer.valvesoftware.com/wiki/Server_queries#A2S_INFO):
	// Port (0x80), SteamID (0x10), SourceTV (0x40), Keywords (0x20), GameID (0x01).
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
	}

	if edf&EDFGameID != 0 {
		if info.GameID, err = r.readUint64(); err != nil {
			return fmt.Errorf("read edf game id: %w", err)
		}
	}

	return nil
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

		// Valve GoldSrc spec includes a NUL separator byte between DownloadLink and Version:
		// https://developer.valvesoftware.com/wiki/Server_queries#Obsolete_GoldSource_Response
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

// parsePlayers parses an A2S_PLAYER (0x44) response payload (starting at the response type byte)
// and applies any automatic (by q.appID) and explicit (q.variant) player-extension hooks.
// It rejects truncated or overstated player lists strictly, returning nil and an error rather than partial entries.
func (q *Queryer) parsePlayers(payload []byte) ([]Player, error) {
	r := newPacketReader(payload)
	respType, err := r.readByte()
	if err != nil {
		return nil, fmt.Errorf("read response type: %w", err)
	}

	if respType != responsePlayer {
		return nil, fmt.Errorf("%w: expected 0x%02x, got 0x%02x",
			errUnexpectedResponse, responsePlayer, respType,
		)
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

	auto := variantForAppID(q.appID)
	if auto != nil && auto.parsePlayers != nil {
		if err := auto.parsePlayers(r, players); err != nil {
			return nil, err
		}
	}
	if q.variant != nil && q.variant != auto && q.variant.parsePlayers != nil {
		if err := q.variant.parsePlayers(r, players); err != nil {
			return nil, err
		}
	}

	return players, nil
}

// parseRules parses an A2S_RULES (0x45) response payload (starting at the response type byte).
// It rejects truncated or overstated rule lists strictly, returning nil and an error rather than partial entries.
func parseRules(payload []byte) ([]Rule, error) {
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
