package a2s

import (
	"bytes"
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
	kind      serverKind
	challenge [4]byte
	hasChal   bool
}

// newQueryer creates a new A2S [protocol.Queryer] backed by c.
func newQueryer(c protocol.Client) protocol.Queryer {
	return &Queryer{
		c:       c,
		bufSize: defaultReadBufferSize,
	}
}

// Query implements [protocol.Queryer] by issuing an A2S_INFO query.
func (q *Queryer) Query() (protocol.Responser, error) {
	return q.QueryInfo()
}

// QueryInfo sends an A2S_INFO request (handling S2C_CHALLENGE retries and
// split/compressed packets) and returns the parsed server [Info].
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
			info, err := ParseInfo(payload)
			if err != nil {
				return nil, err
			}
			// Modern Steam GoldSrc servers (CS 1.6, HL1, TFC, etc.) reply with 0x49
			// Source info format but still use 9-byte GoldSrc split headers. Use a
			// deliberate heuristic inspired by qstat's < 200 threshold, decoding the
			// full uint16 AppID and excluding 0 (used by >16-bit AppIDs).
			if info.Is(ResponseTypeGoldSrc) || (info.AppID > 0 && info.AppID < goldSrcMaxAppID) {
				q.kind = serverKindGoldSrc
			} else {
				q.kind = serverKindSource
			}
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
// and returns the parsed player list.
func (q *Queryer) QueryPlayers() ([]Player, error) {
	payload, err := q.queryWithChallenge(requestPlayer, responsePlayer)
	if err != nil {
		return nil, err
	}
	return ParsePlayers(payload)
}

// QueryRules sends an A2S_RULES request (handling S2C_CHALLENGE negotiation)
// and returns the parsed server rules.
func (q *Queryer) QueryRules() ([]Rule, error) {
	payload, err := q.queryWithChallenge(requestRules, responseRules)
	if err != nil {
		return nil, err
	}
	return ParseRules(payload)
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
		// with both 0x6D and 0x49 packets; drain any trailing info packet left in the
		// receive buffer without resending req.
		var payload []byte
		for stale := range maxStaleInfoPackets + 1 {
			var err error
			payload, err = q.readPacket()
			if err != nil {
				return nil, fmt.Errorf("a2s read 0x%02x: %w", reqType, err)
			}
			if len(payload) < 1 {
				return nil, fmt.Errorf("a2s empty payload: %w", errPacketTooShort)
			}
			if (payload[0] == byte(ResponseTypeSource) || payload[0] == byte(ResponseTypeGoldSrc)) &&
				stale < maxStaleInfoPackets {
				continue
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

// readPacket reads one logical A2S packet, transparently reassembling split
// (0xFFFFFFFE) and bzip2-compressed packets, and returns the payload after the
// 4-byte 0xFFFFFFFF framing header.
func (q *Queryer) readPacket() ([]byte, error) {
	buf := make([]byte, q.bufSize)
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
		return q.readSplitPacket(buf[:n], buf)
	default:
		return nil, fmt.Errorf("%w: 0x%08x", errInvalidHeader, header)
	}
}

// splitStream tracks reassembly state for a single split-packet ID.
type splitStream struct {
	id           uint32
	kind         serverKind
	pending      [][]byte
	pendingBytes int
	fragments    [][]byte
	totalFrags   int
	received     int
	totalLen     int
	compressed   bool
}

// add decodes and stores raw into the stream, returning true once all fragments are present.
func (s *splitStream) add(raw []byte) (bool, error) {
	if s.kind == serverKindUnknown {
		s.kind = detectSplitKind(raw, s.id)
		if s.kind == serverKindUnknown {
			if len(s.pending) >= maxSplitPackets {
				return false, fmt.Errorf("%w: too many unclassified fragments", errSplitPacket)
			}
			if s.pendingBytes+len(raw) > maxDecompressedSize {
				return false, fmt.Errorf("%w: unclassified split payload exceeds limit %d",
					errSplitPacket, maxDecompressedSize)
			}
			s.pending = append(s.pending, bytes.Clone(raw))
			s.pendingBytes += len(raw)
			return false, nil
		}
		for _, p := range s.pending {
			if err := s.addDecoded(p); err != nil {
				return false, err
			}
		}
		s.pending = nil
		s.pendingBytes = 0
	}

	if err := s.addDecoded(raw); err != nil {
		return false, err
	}
	return s.fragments != nil && s.received == s.totalFrags, nil
}

// addDecoded parses a single fragment using the stream's resolved serverKind and records its payload.
func (s *splitStream) addDecoded(raw []byte) error {
	frag, err := parseSplitFragment(raw, s.kind)
	if err != nil {
		return err
	}
	if s.fragments == nil {
		s.totalFrags = frag.total
		s.compressed = frag.compressed
		s.fragments = make([][]byte, s.totalFrags)
	} else if frag.total != s.totalFrags {
		return fmt.Errorf("%w: mismatched fragment count %d (expected %d)",
			errSplitPacket, frag.total, s.totalFrags)
	}
	if s.fragments[frag.index] == nil {
		if s.totalLen+len(frag.payload) > maxDecompressedSize {
			return fmt.Errorf("%w: split payload exceeds limit %d", errSplitPacket, maxDecompressedSize)
		}
		s.fragments[frag.index] = frag.payload
		s.received++
		s.totalLen += len(frag.payload)
	}
	return nil
}

// assemble concatenates all received fragments, decompresses bzip2 payloads when
// flagged, verifies the inner 0xFFFFFFFF header, and returns the payload.
func (s *splitStream) assemble() ([]byte, error) {
	combined := make([]byte, 0, s.totalLen)
	for _, f := range s.fragments {
		combined = append(combined, f...)
	}

	if s.compressed {
		var err error
		combined, err = decompressSplitPayload(combined)
		if err != nil {
			return nil, err
		}
	}

	if len(combined) < 4 {
		return nil, fmt.Errorf("reassembled packet: %w", errPacketTooShort)
	}
	if hdr := binary.LittleEndian.Uint32(combined[:4]); hdr != headerSingleUint32 {
		return nil, fmt.Errorf("%w: reassembled header 0x%08x", errInvalidHeader, hdr)
	}
	return combined[4:], nil
}

// readSplitPacket reassembles a multi-fragment A2S packet starting from the
// first received fragment, tracking multiple packet IDs to tolerate stale or
// malformed UDP fragments and decompressing bzip2 payloads when flagged.
func (q *Queryer) readSplitPacket(first, buf []byte) ([]byte, error) {
	if len(first) < 9 {
		return nil, fmt.Errorf("split packet header: %w", errPacketTooShort)
	}

	streams := make(map[uint32]*splitStream)
	var lastErr error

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
		done, err := s.add(raw)
		if err != nil {
			delete(streams, pktID)
			lastErr = err
			return nil, false
		}
		if !done {
			return nil, false
		}
		payload, err := s.assemble()
		if err != nil {
			delete(streams, pktID)
			lastErr = err
			return nil, false
		}
		return payload, true
	}

	// readBudget tightens the allowed reads once any active stream has a known fragment count.
	readBudget := func() int {
		maxKnown := 0
		for _, s := range streams {
			if s.totalFrags > maxKnown {
				maxKnown = s.totalFrags
			}
		}
		if maxKnown == 0 {
			return maxSplitPackets*2 + 4
		}
		return min(maxSplitPackets*2+4, maxKnown*2+4)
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
