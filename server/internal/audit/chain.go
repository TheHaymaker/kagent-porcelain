package audit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// ChainVersion names the canonical encoding LinkHash hashes. It must match
// audit_chain_hash in migration 000008; change both together, never one.
const ChainVersion = "workbench.audit.v1"

// Genesis is the prev_hash of the first event.
var Genesis = make([]byte, sha256.Size)

// LinkHash is an event's hash in the chain (ADR 0013): SHA-256 over the
// version string, the previous event's hash, and each field as a four-byte
// big-endian length and its UTF-8 bytes. detailJSON is the detail exactly as
// PostgreSQL renders the stored JSONB (detail::text), because that is what the
// database hashed; re-marshalling the map in Go would order keys differently.
//
// This is deliberately a second implementation of the SQL function, so the
// verifier does not have to trust functions stored in the database it checks.
func LinkHash(prev []byte, e store.AuditEvent, detailJSON string) []byte {
	h := sha256.New()
	h.Write([]byte(ChainVersion))
	h.Write(prev)
	for _, f := range []string{
		strconv.FormatInt(e.Seq, 10), e.ID, strconv.FormatInt(e.Time.UnixMicro(), 10), e.Type, e.ActorID, e.OnBehalfOfID,
		e.SessionID, e.TaskID, e.AppID, e.ApprovalID, e.Summary, detailJSON, e.Surface,
	} {
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(f)))
		h.Write(n[:])
		h.Write([]byte(f))
	}
	return h.Sum(nil)
}

// Anchor is a link whose hash was recorded outside the database (a BigQuery
// export row, a log line). If the whole table were rewritten with fresh,
// self-consistent hashes, the anchors would no longer match.
type Anchor struct {
	Seq  int64
	Hash []byte
}

// ChainReport is the result of walking the chain.
type ChainReport struct {
	// OK is true when every link, the head and every anchor checked out.
	OK bool
	// Checked is how many events were walked.
	Checked int64
	// HeadSeq and HeadHash are the last event walked.
	HeadSeq  int64
	HeadHash []byte
	// BrokenAtSeq and BrokenEventID name the first event that failed; zero
	// and empty when the break is not at an event (a missing tail, say).
	BrokenAtSeq   int64
	BrokenEventID string
	// Reason says what failed, in words for an auditor.
	Reason string
}

// ChainStore is what VerifyChain reads.
type ChainStore interface {
	ListAuditChain(ctx context.Context, afterSeq int64, limit int) ([]store.AuditLink, error)
	AuditChainHead(ctx context.Context) (int64, []byte, error)
}

const verifyBatch = 1000

// VerifyChain walks the whole audit chain oldest first and reports the first
// break: an event whose content no longer matches its hash (a changed
// field), or one that does not follow the event before it (a deleted,
// inserted or reordered event). It then checks that the recorded head is the
// last event (a removed tail) and that every anchor matches.
func VerifyChain(ctx context.Context, s ChainStore, anchors ...Anchor) (ChainReport, error) {
	want := map[int64][]byte{}
	for _, a := range anchors {
		want[a.Seq] = a.Hash
	}
	r := ChainReport{HeadHash: Genesis}
	broken := func(l store.AuditLink, reason string) (ChainReport, error) {
		r.BrokenAtSeq, r.BrokenEventID, r.Reason = l.Seq, l.ID, reason
		return r, nil
	}
	for {
		links, err := s.ListAuditChain(ctx, r.HeadSeq, verifyBatch)
		if err != nil {
			return r, err
		}
		for _, l := range links {
			if !bytes.Equal(l.PrevHash, r.HeadHash) {
				return broken(l, "this event does not follow the one before it: an event was removed, inserted or reordered")
			}
			if !bytes.Equal(LinkHash(l.PrevHash, l.AuditEvent, l.DetailJSON), l.Hash) {
				return broken(l, "this event's content does not match its hash: it was changed after it was recorded")
			}
			if a, ok := want[l.Seq]; ok {
				if !bytes.Equal(a, l.Hash) {
					return broken(l, "this event's hash does not match the copy recorded outside the database: the chain was rewritten")
				}
				delete(want, l.Seq)
			}
			r.Checked++
			r.HeadSeq, r.HeadHash = l.Seq, l.Hash
		}
		if len(links) < verifyBatch {
			break
		}
	}
	headSeq, headHash, err := s.AuditChainHead(ctx)
	if err != nil {
		return r, err
	}
	if headSeq != r.HeadSeq || !bytes.Equal(headHash, r.HeadHash) {
		r.Reason = fmt.Sprintf("the chain head records event %d (%s) but the last event is %d: newer events were removed", headSeq, short(headHash), r.HeadSeq)
		return r, nil
	}
	if len(want) > 0 {
		missing := slices.Min(slices.Collect(maps.Keys(want)))
		r.BrokenAtSeq = missing
		r.Reason = fmt.Sprintf("anchored event %d is missing from the chain", missing)
		return r, nil
	}
	r.OK = true
	return r, nil
}

func short(h []byte) string {
	s := hex.EncodeToString(h)
	if len(s) > 12 {
		return s[:12]
	}
	return s
}
